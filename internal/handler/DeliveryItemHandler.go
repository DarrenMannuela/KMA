package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetDeliveryItem(c *gin.Context) {
	var itemOrders []dto.DeliveryItem
	db := Connect()

	results := db.Find(&itemOrders)

	if results.Error != nil {
		dbError(c, results.Error)
		return
	}

	c.JSON(200, itemOrders)
}

func PostDeliveryItem(c *gin.Context) {
	var line dto.DeliveryItem
	db := connectAs(c)

	if err := c.ShouldBindBodyWithJSON(&line); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if msg := qtyError(line.Amount); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	// The checks run inside the transaction (it holds the write lock from
	// its start): two people adding the last pieces of an item at once are
	// taken one after the other, and the second is told there's nothing
	// left to deliver.
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := refuseCancelledDelivery(tx, line.DeliveryId); err != nil {
			return err
		}
		before, err := shippedBefore(tx, []dto.DeliveryItem{line})
		if err != nil {
			return err
		}
		if err := tx.Create(&line).Error; err != nil {
			return err
		}
		if err := refuseOverShipping(tx, before); err != nil {
			return err
		}
		return record(tx, change{kind: "delivery", recordId: line.DeliveryId, orderId: deliveryOrderPtr(tx, line.DeliveryId), action: "line_added",
			subject: lineLabel(line.ItemName, line.Size), changes: valuesOf(line, true, "amount", "box_number")})
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(201, line)
}

// refuseCancelledDelivery refuses a new line on a delivery whose order is
// cancelled: a cancelled order takes no new deliveries, so it takes no new
// lines on its old ones either. A delivery that isn't there is left to the
// foreign key (400).
func refuseCancelledDelivery(tx *gorm.DB, deliveryId string) error {
	orderId, err := deliveryOrder(tx, deliveryId)
	if err != nil || orderId == "" {
		return err
	}
	return refuseIfCancelled(tx, orderId)
}

// deliveryOrder is the order a delivery is for, or "" (an SJ, or no such
// delivery).
func deliveryOrder(tx *gorm.DB, deliveryId string) (string, error) {
	var d dto.Delivery
	err := tx.Select("id", "order_id").Where("id = ?", deliveryId).First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && d.OrderId == nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return *d.OrderId, nil
}

// ── Not delivering more than was ordered ──
//
// A DO line delivers some of an order's item, matched by name and size as
// the app's "left to deliver" does. A write may not take the delivered
// total of an item past what the order has; a line that matches no item on
// the order (something extra, a document) isn't counted. Totals already
// over (an item's quantity lowered after it was delivered) don't block
// edits that leave them no higher.

type shipKey struct{ order, name, size string }

func shipKeyOf(orderId string, line dto.DeliveryItem) shipKey {
	size := ""
	if line.Size != nil {
		size = *line.Size
	}
	return shipKey{orderId, line.ItemName, size}
}

func shippedTotal(tx *gorm.DB, k shipKey) (int64, error) {
	var n int64
	err := tx.Table("delivery_items AS di").Joins("JOIN deliveries AS d ON d.id = di.delivery_id").
		Where("d.order_id = ? AND di.item_name = ? AND COALESCE(di.size, '') = ?", k.order, k.name, k.size).
		Select("COALESCE(SUM(di.amount), 0)").Scan(&n).Error
	return n, err
}

// shippedBefore records, for each line's item, how much was delivered
// before the write.
func shippedBefore(tx *gorm.DB, lines []dto.DeliveryItem) (map[shipKey]int64, error) {
	out := map[shipKey]int64{}
	for _, l := range lines {
		orderId, err := deliveryOrder(tx, l.DeliveryId)
		if err != nil {
			return nil, err
		}
		if orderId == "" {
			continue
		}
		k := shipKeyOf(orderId, l)
		if _, seen := out[k]; seen {
			continue
		}
		n, err := shippedTotal(tx, k)
		if err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, nil
}

// refuseOverShipping, run after the write, refuses it if it took an item's
// delivered total past the order's quantity.
func refuseOverShipping(tx *gorm.DB, before map[shipKey]int64) error {
	for k, was := range before {
		var ordered struct {
			N   int64
			Sum int64
		}
		if err := tx.Model(&dto.Items{}).
			Where("order_id = ? AND item_name = ? AND COALESCE(size, '') = ?", k.order, k.name, k.size).
			Select("COUNT(*) AS n, COALESCE(SUM(amount), 0) AS sum").Scan(&ordered).Error; err != nil {
			return err
		}
		if ordered.N == 0 {
			continue
		}
		now, err := shippedTotal(tx, k)
		if err != nil {
			return err
		}
		if now > ordered.Sum && now > was {
			label := k.name
			if k.size != "" {
				label += " " + k.size
			}
			return batchError{http.StatusConflict, fmt.Sprintf("Order %s has %d of %s, and this would deliver %d in all. Lower the quantity.", k.order, ordered.Sum, label, now)}
		}
	}
	return nil
}

func UpdateDeliveryItem(c *gin.Context) {
	id := c.Param("id")
	db := connectAs(c)

	// Which fields this edit sends; the others stay as they are now in the
	// database (not as they were when the editor opened), so two people
	// changing different fields of a line don't undo each other.
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	var body dto.DeliveryItem
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	updates := map[string]interface{}{}
	if _, ok := raw["delivery_id"]; ok {
		updates["delivery_id"] = body.DeliveryId
	}
	if _, ok := raw["item_name"]; ok {
		updates["item_name"] = body.ItemName
	}
	if _, ok := raw["size"]; ok {
		updates["size"] = body.Size
	}
	if _, ok := raw["amount"]; ok {
		if msg := qtyError(body.Amount); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
		updates["amount"] = body.Amount
	}
	if _, ok := raw["box_number"]; ok {
		updates["box_number"] = body.BoxNumber
	}

	var updated dto.DeliveryItem
	err := db.Transaction(func(tx *gorm.DB) error {
		var cur dto.DeliveryItem
		if err := tx.Where("id = ?", id).First(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return batchError{http.StatusNotFound, "Item Order not found"}
			}
			return err
		}
		next := cur
		if v, ok := updates["delivery_id"]; ok {
			next.DeliveryId = v.(string)
		}
		if v, ok := updates["item_name"]; ok {
			next.ItemName = v.(string)
		}
		if _, ok := updates["size"]; ok {
			next.Size = body.Size
		}
		// The cancelled-order check only when the line moves to another
		// delivery (editing a line already on it stays possible).
		if next.DeliveryId != cur.DeliveryId {
			if err := refuseCancelledDelivery(tx, next.DeliveryId); err != nil {
				return err
			}
		}
		before, err := shippedBefore(tx, []dto.DeliveryItem{next})
		if err != nil {
			return err
		}
		if len(updates) > 0 {
			res := tx.Model(&dto.DeliveryItem{}).Where("id = ?", cur.Id).Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errChangedElsewhere
			}
		}
		if err := refuseOverShipping(tx, before); err != nil {
			return err
		}
		if err := tx.Where("id = ?", cur.Id).First(&updated).Error; err != nil {
			return err
		}
		return recordDeliveryLineEdit(tx, cur, updated)
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// recordDeliveryLineEdit writes a line edit to its delivery's history; a
// line moved to another delivery leaves the one and joins the other.
func recordDeliveryLineEdit(tx *gorm.DB, before, after dto.DeliveryItem) error {
	label := lineLabel(before.ItemName, before.Size)
	if after.DeliveryId != before.DeliveryId {
		if err := record(tx, change{kind: "delivery", recordId: before.DeliveryId, orderId: deliveryOrderPtr(tx, before.DeliveryId), action: "line_removed",
			subject: label, changes: valuesOf(before, false, "amount", "box_number")}); err != nil {
			return err
		}
		return record(tx, change{kind: "delivery", recordId: after.DeliveryId, orderId: deliveryOrderPtr(tx, after.DeliveryId), action: "line_added",
			subject: lineLabel(after.ItemName, after.Size), changes: valuesOf(after, true, "amount", "box_number")})
	}
	return record(tx, change{kind: "delivery", recordId: after.DeliveryId, orderId: deliveryOrderPtr(tx, after.DeliveryId), action: "line_changed",
		subject: label, changes: changedFields(before, after, "item_name", "size", "amount", "box_number")})
}

// DeleteDeliveryItem removes one line of a DO/SJ, keeping it in the trash
// like a deleted delivery: the 204 carries X-Restore-Id, so the toast's Undo
// puts the line back.
func DeleteDeliveryItem(c *gin.Context) {
	id := c.Param("id")
	deleteWithTrash(c, "delivery_item", id, "Item Order not found", func(tx *gorm.DB) (any, error) {
		var line dto.DeliveryItem
		if err := tx.Where("id = ?", id).First(&line).Error; err != nil {
			return nil, err
		}
		return line, tx.Where("id = ?", id).Delete(&dto.DeliveryItem{}).Error
	})
}
