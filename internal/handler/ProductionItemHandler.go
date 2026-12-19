package handler

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetProductionItems(c *gin.Context) {
	var items []dto.ProductionItem
	db := Connect()

	if err := db.Find(&items).Error; err != nil {
		dbError(c, err)
		return
	}

	c.JSON(http.StatusOK, items)
}

// GetProductionItemsByHeader returns items for a single Kas Bon.
func GetProductionItemsByHeader(c *gin.Context) {
	headerId := c.Query("header_id")
	if headerId == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "header_id is required"})
		return
	}

	var items []dto.ProductionItem
	db := Connect()

	if err := db.Where("header_id = ?", headerId).Find(&items).Error; err != nil {
		dbError(c, err)
		return
	}

	c.JSON(http.StatusOK, items)
}

func GetProductionItemsGrouped(c *gin.Context) {
	var items []dto.ProductionItem
	db := Connect()

	if err := db.Find(&items).Error; err != nil {
		dbError(c, err)
		return
	}

	grouped := make(map[string][]dto.ProductionItem)
	for _, item := range items {
		grouped[item.HeaderId] = append(grouped[item.HeaderId], item)
	}

	c.JSON(http.StatusOK, grouped)
}

func PostProductionItem(c *gin.Context) {
	var item dto.ProductionItem

	db := Connect()
	if err := c.ShouldBindBodyWithJSON(&item); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	if item.HeaderId == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "header_id is required"})
		return
	}

	if refuseLine(c, &item) {
		return
	}
	if err := db.Create(&item).Error; err != nil {
		writeError(c, err, "Database insert failed")
		return
	}

	c.JSON(http.StatusCreated, item)
}

func UpdateProductionItem(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid item id"})
		return
	}
	cols, ok := sentColumns(c, "header_id", "material_name", "price", "si_unit", "amount", "supplier_id", "order_id")
	if !ok {
		return
	}

	// Read, apply what was sent and write inside one transaction (it holds
	// the write lock from its start), and write only the columns sent: a
	// line deleted meanwhile is reported instead of being written back
	// into existence, and two people editing different fields of a line
	// don't undo each other.
	var line dto.ProductionItem
	err = Connect().Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&line, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return batchError{http.StatusNotFound, "Production item not found"}
			}
			return err
		}
		if err := c.ShouldBindBodyWithJSON(&line); err != nil {
			return batchError{http.StatusBadRequest, "Invalid JSON"}
		}
		line.Id = uint(id)
		if msg := lineError(&line); msg != "" {
			return batchError{http.StatusBadRequest, msg}
		}
		if len(cols) == 0 {
			return nil
		}
		res := tx.Model(&dto.ProductionItem{}).Where("id = ?", id).Select(cols).Updates(&line)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errChangedElsewhere
		}
		return nil
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusOK, line)
}

func DeleteProductionItem(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid item id"})
		return
	}

	db := Connect()
	result := db.Where("id = ?", id).Delete(&dto.ProductionItem{})
	if result.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Delete failed"})
		return
	}

	if result.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Production item not found"})
		return
	}

	c.Status(http.StatusNoContent)
}
