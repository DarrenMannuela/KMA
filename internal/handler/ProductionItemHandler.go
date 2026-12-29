package handler

import (
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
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
