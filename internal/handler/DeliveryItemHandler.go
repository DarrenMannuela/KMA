package handler

import (
	"errors"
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
	var newDeliveryItems dto.DeliveryItem
	db := Connect()

	if err := c.ShouldBindBodyWithJSON(&newDeliveryItems); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	if deliveryLineRefused(c, db, &newDeliveryItems) {
		return
	}

	results := db.Create(&newDeliveryItems)
	if results.Error != nil {
		writeError(c, results.Error, "Database insert failed")
		return
	}
	c.JSON(201, newDeliveryItems)
}

// deliveryLineRefused answers for a delivery line that can't be saved: a
// quantity out of range (the same limits as an order's items), or a new
// line on a delivery whose order is cancelled — a cancelled order takes no
// new deliveries, so it takes no new lines on its old ones either. A
// delivery that isn't there is left to the foreign key (400).
func deliveryLineRefused(c *gin.Context, db *gorm.DB, line *dto.DeliveryItem) bool {
	if msg := qtyError(line.Amount); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return true
	}
	var d dto.Delivery
	err := db.Select("id", "order_id").Where("id = ?", line.DeliveryId).First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false
	}
	if err != nil {
		dbError(c, err)
		return true
	}
	return d.OrderId != nil && itemRefused(c, db, *d.OrderId)
}

func UpdateDeliveryItem(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	// Load first, then bind: only the fields sent overwrite the row.
	var existing dto.DeliveryItem
	if result := db.Where("id = ?", id).First(&existing); result.Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Item Order not found"})
		return
	}
	originalId := existing.Id
	originalDelivery := existing.DeliveryId

	if err := c.ShouldBindBodyWithJSON(&existing); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	// Pin the id back: a stray "id" in the body would make Save() update the
	// wrong row (or none).
	existing.Id = originalId

	// Quantity always; the cancelled-order check only when the line moves to
	// another delivery (editing a line already on it stays possible).
	if msg := qtyError(existing.Amount); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	if existing.DeliveryId != originalDelivery && deliveryLineRefused(c, db, &existing) {
		return
	}

	if result := db.Save(&existing); result.Error != nil {
		writeError(c, result.Error, "Update failed")
		return
	}
	c.JSON(http.StatusOK, existing)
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
