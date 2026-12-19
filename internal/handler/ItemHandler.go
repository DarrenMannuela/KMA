package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func GetItems(c *gin.Context) {
	var items []dto.Items
	db := Connect()

	results := db.Find(&items)
	if results.Error != nil {
		dbError(c, results.Error)
		return
	}

	c.JSON(200, items)

}

// GetItemByID fetches one line item by its numeric id.
func GetItemByID(c *gin.Context) {
	id := c.Param("id")
	var item dto.Items
	db := Connect()

	if err := db.Where("id = ?", id).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Item not found"})
		return
	}
	c.JSON(http.StatusOK, item)
}

func GetItemsByOrder(c *gin.Context) {
	id := c.Query("order_id")
	var items []dto.Items
	db := Connect()
	result := db.Where("order_id = ?", id).Find(&items)
	if result.Error != nil {
		dbError(c, result.Error)
		return
	}
	c.JSON(200, items)
}

func PostItems(c *gin.Context) {
	var newItem dto.Items
	db := connectAs(c)

	if err := c.ShouldBindBodyWithJSON(&newItem); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	if msg := firstError(qtyError(newItem.Amount), priceError(newItem.Price)); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	// Worked out here, not taken from the request: a sub_total that
	// disagreed with quantity × price went straight into the invoices.
	newItem.SubTotal = int64(newItem.Amount) * newItem.Price

	// The cancelled-order check runs inside the transaction (which holds
	// the write lock from its start), so an item can't slip onto an order
	// someone is cancelling at the same moment.
	// Upsert on idx_items_dedupe (order_id, item_name, size, price): the same
	// item again adds its amount and sub_total to the existing row, atomically,
	// for every caller. The order's invoices follow the new total in the same
	// transaction, so a failure never leaves them disagreeing with the items.
	var final dto.Items
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := refuseIfCancelled(tx, newItem.OrderId); err != nil {
			return err
		}
		// The same item already there takes the amount (see above); the
		// history says so rather than "added".
		prior, priorErr := findExactItem(tx, newItem.OrderId, newItem.ItemName, newItem.Size, newItem.Price)
		if priorErr != nil && !errors.Is(priorErr, gorm.ErrRecordNotFound) {
			return priorErr
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "order_id"}, {Name: "item_name"}, {Name: "size"}, {Name: "price"},
			},
			DoUpdates: clause.Assignments(map[string]interface{}{
				"amount":    gorm.Expr("amount + ?", newItem.Amount),
				"sub_total": gorm.Expr("sub_total + ?", newItem.SubTotal),
			}),
		}).Omit("Orders").Create(&newItem).Error; err != nil {
			return err
		}
		// Re-read the row: after a merge the struct still holds what was sent,
		// not the total.
		var err error
		final, err = findExactItem(tx, newItem.OrderId, newItem.ItemName, newItem.Size, newItem.Price)
		if err != nil {
			return err
		}
		ch := change{kind: "order", recordId: final.OrderId, orderId: strPtr(final.OrderId), subject: lineLabel(final.ItemName, final.Size)}
		if priorErr == nil {
			ch.action, ch.changes = "line_changed", changedFields(prior, final, "amount")
		} else {
			ch.action, ch.changes = "line_added", valuesOf(final, true, "amount", "price")
		}
		if err := record(tx, ch); err != nil {
			return err
		}
		return syncOrderInvoices(tx, newItem.OrderId)
	})
	if err != nil {
		// An order deleted meanwhile is a missing link (400), not a 500.
		answerTxError(c, err)
		return
	}
	c.JSON(201, final)
}

// findExactItem looks up a row by the four idx_items_dedupe columns (a nil
// size needs IS NULL). Returns gorm.ErrRecordNotFound when nothing matches.
func findExactItem(db *gorm.DB, orderId, itemName string, size *string, price int64) (dto.Items, error) {
	var item dto.Items
	q := db.Where("order_id = ? AND item_name = ? AND price = ?", orderId, itemName, price)
	if size != nil {
		q = q.Where("size = ?", *size)
	} else {
		q = q.Where("size IS NULL")
	}
	err := q.First(&item).Error
	return item, err
}

func UpdateItems(c *gin.Context) {
	id := c.Param("id")
	db := connectAs(c)

	var existing dto.Items
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Item not found"})
		return
	}

	// Which fields this PATCH sends; the others stay as they are. The body is
	// cached, so binding it twice is safe.
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	var body dto.Items
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	updates := map[string]interface{}{}
	if _, ok := raw["order_id"]; ok {
		updates["order_id"] = body.OrderId
	}
	if _, ok := raw["item_name"]; ok {
		updates["item_name"] = body.ItemName
	}
	if _, ok := raw["size"]; ok {
		updates["size"] = body.Size
	}
	if _, ok := raw["amount"]; ok {
		updates["amount"] = body.Amount
	}
	if _, ok := raw["price"]; ok {
		updates["price"] = body.Price
	}
	// sub_total is always quantity × price, worked out here from the row as
	// it will be; whatever the request said it was is ignored.
	_, amountSent := raw["amount"]
	_, priceSent := raw["price"]
	_, subSent := raw["sub_total"]
	if amountSent || priceSent || subSent {
		amount, price := existing.Amount, existing.Price
		if amountSent {
			amount = body.Amount
		}
		if priceSent {
			price = body.Price
		}
		if msg := firstError(qtyError(amount), priceError(price)); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
		// Worked out in the UPDATE itself from whichever of the two wasn't
		// sent, so a quantity and a price edited at the same moment by two
		// people still multiply to the row's real sub_total.
		switch {
		case amountSent && priceSent:
			updates["sub_total"] = int64(amount) * price
		case amountSent:
			updates["sub_total"] = gorm.Expr("? * price", int64(amount))
		case priceSent:
			updates["sub_total"] = gorm.Expr("amount * ?", price)
		default:
			updates["sub_total"] = gorm.Expr("amount * price")
		}
	}

	_, orderIdChanging := raw["order_id"]
	_, itemNameChanging := raw["item_name"]
	_, sizeChanging := raw["size"]
	_, priceChanging := raw["price"]
	dupeMsg := "An item with this name, size, and price already exists on this order — adjust the quantity on that row instead of creating a duplicate"

	// Everything below reads the row again inside the transaction (it holds
	// the write lock from its start), so the checks see what is there now:
	// an order cancelled, or the item deleted, while this edit was open.
	err := db.Transaction(func(tx *gorm.DB) error {
		var cur dto.Items
		if err := tx.Where("id = ?", existing.Id).First(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errChangedElsewhere
			}
			return err
		}
		newOrder := cur.OrderId
		if orderIdChanging {
			newOrder = body.OrderId
		}
		if err := refuseIfCancelled(tx, cur.OrderId, newOrder); err != nil {
			return err
		}
		if len(updates) == 0 {
			return nil
		}
		// An edit that makes this item equal to another one on the order
		// would break idx_items_dedupe: answer 409 instead of a 500. Only
		// checked when a dedupe field changes.
		if orderIdChanging || itemNameChanging || sizeChanging || priceChanging {
			name, size, price := cur.ItemName, cur.Size, cur.Price
			if itemNameChanging {
				name = body.ItemName
			}
			if sizeChanging {
				size = body.Size
			}
			if priceChanging {
				price = body.Price
			}
			// Not found is the normal case (no collision).
			if dupe, err := findExactItem(tx, newOrder, name, size, price); err == nil && dupe.Id != cur.Id {
				return batchError{http.StatusConflict, dupeMsg}
			}
		}
		// The row and its order's invoices (and a previous order's, if it
		// moved) change together or not at all.
		res := tx.Model(&dto.Items{}).Where("id = ?", cur.Id).Omit("Orders").Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errChangedElsewhere
		}
		// The item change goes in the history before the invoice sums
		// that follow it.
		if err := recordItemEdit(tx, cur); err != nil {
			return err
		}
		if err := syncOrderInvoices(tx, cur.OrderId); err != nil {
			return err
		}
		if newOrder != cur.OrderId {
			return syncOrderInvoices(tx, newOrder)
		}
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": dupeMsg})
			return
		}
		answerTxError(c, err)
		return
	}

	var updated dto.Items
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func DeleteItems(c *gin.Context) {
	id := c.Param("id")
	db := connectAs(c)

	// The cancelled-order check, the delete and the invoices following the
	// new total, together.
	var found bool
	err := db.Transaction(func(tx *gorm.DB) error {
		var existing dto.Items
		if err := tx.Where("id = ?", id).First(&existing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		if err := refuseIfCancelled(tx, existing.OrderId); err != nil {
			return err
		}
		result := tx.Where("id = ?", id).Delete(&dto.Items{})
		if result.Error != nil {
			return result.Error
		}
		found = result.RowsAffected > 0
		if !found {
			return nil
		}
		if err := record(tx, change{kind: "order", recordId: existing.OrderId, orderId: strPtr(existing.OrderId), action: "line_removed",
			subject: lineLabel(existing.ItemName, existing.Size), changes: valuesOf(existing, false, "amount", "price")}); err != nil {
			return err
		}
		return syncOrderInvoices(tx, existing.OrderId)
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "Item not found"})
		return
	}
	c.Status(http.StatusNoContent)
}

// recordItemEdit writes an item edit to its order's history; an item moved
// to another order leaves the one and joins the other.
func recordItemEdit(tx *gorm.DB, before dto.Items) error {
	var after dto.Items
	if err := tx.Where("id = ?", before.Id).First(&after).Error; err != nil {
		return err
	}
	label := lineLabel(before.ItemName, before.Size)
	if after.OrderId != before.OrderId {
		if err := record(tx, change{kind: "order", recordId: before.OrderId, orderId: strPtr(before.OrderId), action: "line_removed",
			subject: label, changes: valuesOf(before, false, "amount", "price")}); err != nil {
			return err
		}
		return record(tx, change{kind: "order", recordId: after.OrderId, orderId: strPtr(after.OrderId), action: "line_added",
			subject: lineLabel(after.ItemName, after.Size), changes: valuesOf(after, true, "amount", "price")})
	}
	return record(tx, change{kind: "order", recordId: after.OrderId, orderId: strPtr(after.OrderId), action: "line_changed",
		subject: label, changes: changedFields(before, after, "item_name", "size", "amount", "price")})
}

// itemRefused answers 409 when an item's order is cancelled (a cancelled
// order takes no item changes), and reports whether it did.
func itemRefused(c *gin.Context, db *gorm.DB, orderIds ...string) bool {
	err := refuseIfCancelled(db, orderIds...)
	if err == nil {
		return false
	}
	var ce cancelledOrderError
	if errors.As(err, &ce) {
		c.JSON(http.StatusConflict, gin.H{"error": ce.Error()})
		return true
	}
	dbError(c, err)
	return true
}
