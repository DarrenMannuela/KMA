package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetDelivery(c *gin.Context) {
	var deliveries []dto.Delivery
	db := Connect()

	results := db.Find(&deliveries)
	if results.Error != nil {
		dbError(c, results.Error)
		return
	}
	c.JSON(200, deliveries)
}

const badDeliveryDayMsg = "A delivery needs a real date, between 2000 and 2100"

// refuseDeliveryDay answers 400 for a day no delivery can have: none at all
// (null, which would be stored as the year 1), or a half-typed year ("0026").
func refuseDeliveryDay(c *gin.Context, day time.Time) bool {
	if y := day.Year(); y >= 2000 && y <= 2100 {
		return false
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": badDeliveryDayMsg})
	return true
}

func GetDeliveryByID(c *gin.Context) {
	id := strings.TrimPrefix(c.Param("id"), "/")
	var delivery dto.Delivery
	db := Connect()

	result := db.Where("id = ?", id).First(&delivery)
	if result.Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Delivery not found"})
		return
	}
	c.JSON(http.StatusOK, delivery)
}

func PostDelivery(c *gin.Context) {
	var newDeliveries dto.Delivery
	db := connectAs(c)

	if err := c.ShouldBindBodyWithJSON(&newDeliveries); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	if refuseDocID(c, &newDeliveries.Id) {
		return
	}
	if !newDeliveries.Date.IsZero() && refuseDeliveryDay(c, newDeliveries.Date) {
		return
	}

	// The checks run inside the transaction (it holds the write lock from
	// its start), so a delivery can't slip onto an order someone is
	// cancelling at the same moment.
	err := db.Transaction(func(tx *gorm.DB) error {
		// A cancelled order isn't delivered.
		if newDeliveries.OrderId != nil {
			if err := refuseIfCancelled(tx, *newDeliveries.OrderId); err != nil {
				return err
			}
		}
		// As PostOrders: delivery IDs are suggested by clients too, so a
		// clash answers 409.
		if taken, err := exists(tx, &dto.Delivery{}, newDeliveries.Id); err != nil || taken {
			if err != nil {
				return err
			}
			return batchError{http.StatusConflict, "A delivery with this ID already exists"}
		}
		if err := tx.Create(&newDeliveries).Error; err != nil {
			return err
		}
		return record(tx, change{kind: "delivery", recordId: newDeliveries.Id, orderId: newDeliveries.OrderId, action: "created"})
	})
	if err != nil {
		if isUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "A delivery with this ID already exists"})
			return
		}
		answerTxError(c, err)
		return
	}
	c.JSON(201, newDeliveries)

}

func UpdateDelivery(c *gin.Context) {
	id := strings.TrimPrefix(c.Param("id"), "/")
	db := connectAs(c)

	var existing dto.Delivery
	if result := db.Where("id = ?", id).First(&existing); result.Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Delivery not found"})
		return
	}

	// Precheck a new id and update anchored to the old one (binding onto the
	// loaded row and calling Save() would update zero rows on a rename).
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	var body dto.Delivery
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	newId := existing.Id
	if _, ok := raw["id"]; ok && body.Id != "" && body.Id != existing.Id {
		if refuseDocID(c, &body.Id) {
			return
		}
		newId = body.Id
	}
	if newId != existing.Id {
		var conflict dto.Delivery
		if err := db.Where("id = ?", newId).First(&conflict).Error; err == nil {
			c.JSON(http.StatusConflict, gin.H{"error": "A delivery with this ID already exists"})
			return
		}
	}

	updates := map[string]interface{}{"id": newId}
	_, orderSent := raw["order_id"]
	if _, ok := raw["type"]; ok {
		updates["type"] = body.Type
	}
	if _, ok := raw["client_id"]; ok {
		updates["client_id"] = body.ClientId
	}
	if _, ok := raw["client_contact_id"]; ok {
		updates["client_contact_id"] = body.ClientContactId
	}
	if _, ok := raw["company"]; ok {
		updates["company"] = body.Company
	}
	if _, ok := raw["address"]; ok {
		updates["address"] = body.Address
	}
	if _, ok := raw["po_number"]; ok {
		updates["po_number"] = body.PoNumber
	}
	if _, ok := raw["phone_number"]; ok {
		updates["phone_number"] = body.PhoneNumber
	}
	if _, ok := raw["contact_person"]; ok {
		updates["contact_person"] = body.ContactPerson
	}
	// The day it goes out can move, but not be emptied: the printed DO or SJ
	// always carries one.
	if _, ok := raw["date"]; ok {
		if refuseDeliveryDay(c, body.Date) {
			return
		}
		updates["date"] = body.Date
	}
	if _, ok := raw["order_id"]; ok {
		updates["order_id"] = body.OrderId
	}

	// Anchored to the OLD id — this is the fix. Same reasoning as
	// UpdateOrders: required both to hit the right row and to trigger any
	// ON UPDATE CASCADE if delivery_item has an FK to this id.
	// The checks run inside the transaction (it holds the write lock from
	// its start), against the delivery as it is now.
	err := db.Transaction(func(tx *gorm.DB) error {
		var cur dto.Delivery
		if err := tx.Where("id = ?", existing.Id).First(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errChangedElsewhere
			}
			return err
		}
		if newId != cur.Id {
			if taken, err := exists(tx, &dto.Delivery{}, newId); err != nil || taken {
				if err != nil {
					return err
				}
				return batchError{http.StatusConflict, "A delivery with this ID already exists"}
			}
		}
		// Moved to another order: a cancelled one takes no deliveries, and
		// its lines must not deliver more than that order has.
		moving := orderSent && body.OrderId != nil && (cur.OrderId == nil || *cur.OrderId != *body.OrderId)
		var before map[shipKey]int64
		if moving {
			if err := refuseIfCancelled(tx, *body.OrderId); err != nil {
				return err
			}
		}
		res := tx.Model(&dto.Delivery{}).Where("id = ?", cur.Id).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errChangedElsewhere
		}
		if err := recordDeliveryEdit(tx, cur, newId, updates); err != nil {
			return err
		}
		if !moving {
			return nil
		}
		// What the new order had delivered before these lines arrived.
		var lines []dto.DeliveryItem
		if err := tx.Where("delivery_id = ?", newId).Find(&lines).Error; err != nil {
			return err
		}
		before = map[shipKey]int64{}
		for _, l := range lines {
			k := shipKeyOf(*body.OrderId, l)
			if _, seen := before[k]; seen {
				continue
			}
			n, err := shippedTotal(tx, k)
			if err != nil {
				return err
			}
			var mine int64
			for _, o := range lines {
				if shipKeyOf(*body.OrderId, o) == k {
					mine += int64(o.Amount)
				}
			}
			before[k] = n - mine
		}
		return refuseOverShipping(tx, before)
	})
	if err != nil {
		if isUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "A delivery with this ID already exists"})
			return
		}
		answerTxError(c, err)
		return
	}

	var updated dto.Delivery
	if err := db.Where("id = ?", newId).First(&updated).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// recordDeliveryEdit writes a delivery edit to its history: a new number,
// then the fields that changed.
func recordDeliveryEdit(tx *gorm.DB, before dto.Delivery, newId string, updates map[string]interface{}) error {
	var after dto.Delivery
	if err := tx.Where("id = ?", newId).First(&after).Error; err != nil {
		return err
	}
	if newId != before.Id {
		if err := moveHistory(tx, "delivery", before.Id, newId); err != nil {
			return err
		}
		if err := record(tx, renamed("delivery", before.Id, newId, after.OrderId)); err != nil {
			return err
		}
	}
	cols := make([]string, 0, len(updates))
	for col := range updates {
		if col != "id" {
			cols = append(cols, col)
		}
	}
	return record(tx, change{kind: "delivery", recordId: newId, orderId: after.OrderId, action: "updated",
		changes: namedClients(tx, changedFields(before, after, cols...))})
}

func DeleteDelivery(c *gin.Context) {
	id := strings.TrimPrefix(c.Param("id"), "/")
	deleteWithTrash(c, "delivery", id, "Delivery not found", func(tx *gorm.DB) (any, error) {
		snap, err := snapshotDelivery(tx, id)
		if err != nil {
			return nil, err
		}
		return snap, tx.Where("id = ?", id).Delete(&dto.Delivery{}).Error
	})
}
