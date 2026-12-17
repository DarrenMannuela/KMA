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
	db := Connect()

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

	if itemRefused(c, db, newItem.OrderId) {
		return
	}

	// Upsert on idx_items_dedupe (order_id, item_name, size, price): the same
	// item again adds its amount and sub_total to the existing row, atomically,
	// for every caller. The order's invoices follow the new total in the same
	// transaction, so a failure never leaves them disagreeing with the items.
	var final dto.Items
	err := db.Transaction(func(tx *gorm.DB) error {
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
		if err := syncOrderInvoices(tx, newItem.OrderId); err != nil {
			return err
		}
		// Re-read the row: after a merge the struct still holds what was sent,
		// not the total.
		var err error
		final, err = findExactItem(tx, newItem.OrderId, newItem.ItemName, newItem.Size, newItem.Price)
		return err
	})
	if err != nil {
		dbError(c, err)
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
	db := Connect()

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
		updates["sub_total"] = int64(amount) * price
	}

	// An edit that makes this item equal to another one on the order would
	// break idx_items_dedupe: answer 409 instead of a 500. Only checked when a
	// dedupe field changes.
	_, orderIdChanging := raw["order_id"]
	_, itemNameChanging := raw["item_name"]
	_, sizeChanging := raw["size"]
	_, priceChanging := raw["price"]

	if orderIdChanging || itemNameChanging || sizeChanging || priceChanging {
		resultOrderId := existing.OrderId
		if orderIdChanging {
			resultOrderId = body.OrderId
		}
		resultItemName := existing.ItemName
		if itemNameChanging {
			resultItemName = body.ItemName
		}
		resultSize := existing.Size
		if sizeChanging {
			resultSize = body.Size
		}
		resultPrice := existing.Price
		if priceChanging {
			resultPrice = body.Price
		}

		// A not-found error here is the expected/normal case (no
		// collision) — only a genuine match (err == nil) is worth acting
		// on, so this intentionally doesn't treat findErr as fatal.
		dupe, findErr := findExactItem(db, resultOrderId, resultItemName, resultSize, resultPrice)
		if findErr == nil && dupe.Id != existing.Id {
			c.JSON(http.StatusConflict, gin.H{
				"error": "An item with this name, size, and price already exists on this order — adjust the quantity on that row instead of creating a duplicate",
			})
			return
		}
	}

	newOrder := existing.OrderId
	if v, ok := updates["order_id"].(string); ok {
		newOrder = v
	}
	if itemRefused(c, db, existing.OrderId, newOrder) {
		return
	}

	if len(updates) > 0 {
		// The row and its order's invoices (and a previous order's, if it
		// moved) change together or not at all. db.Model(&existing) anchors
		// the WHERE clause to existing's primary key, which never changes.
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&existing).Omit("Orders").Updates(updates).Error; err != nil {
				return err
			}
			if err := syncOrderInvoices(tx, existing.OrderId); err != nil {
				return err
			}
			if newOrder != existing.OrderId {
				return syncOrderInvoices(tx, newOrder)
			}
			return nil
		})
		if err != nil {
			if isUniqueViolation(err) {
				c.JSON(http.StatusConflict, gin.H{"error": "An item with this name, size, and price already exists on this order — adjust the quantity on that row instead of creating a duplicate"})
				return
			}
			dbError(c, err)
			return
		}
	}

	var updated dto.Items
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update saved but the record could not be reloaded"})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func DeleteItems(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.Items
	if err := db.Where("id = ?", id).First(&existing).Error; err == nil && itemRefused(c, db, existing.OrderId) {
		return
	}

	// The delete and the invoices following the new total, together.
	var found bool
	err := db.Transaction(func(tx *gorm.DB) error {
		result := tx.Where("id = ?", id).Delete(&dto.Items{})
		if result.Error != nil {
			return result.Error
		}
		found = result.RowsAffected > 0
		if !found {
			return nil
		}
		return syncOrderInvoices(tx, existing.OrderId)
	})
	if err != nil {
		dbError(c, err)
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "Item not found"})
		return
	}
	c.Status(http.StatusNoContent)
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
