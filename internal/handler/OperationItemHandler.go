package handler

import (
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func GetOperationItems(c *gin.Context) {
	var items []dto.OperationItem
	db := Connect()

	if err := db.Find(&items).Error; err != nil {
		dbError(c, err)
		return
	}

	c.JSON(http.StatusOK, items)
}

func GetOperationItemsByHeader(c *gin.Context) {
	headerId := c.Query("header_id")
	if headerId == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "header_id is required"})
		return
	}

	var items []dto.OperationItem
	db := Connect()

	if err := db.Where("header_id = ?", headerId).Find(&items).Error; err != nil {
		dbError(c, err)
		return
	}

	c.JSON(http.StatusOK, items)
}

func GetOperationItemsGrouped(c *gin.Context) {
	var items []dto.OperationItem
	db := Connect()

	if err := db.Find(&items).Error; err != nil {
		dbError(c, err)
		return
	}

	grouped := make(map[string][]dto.OperationItem)
	for _, item := range items {
		grouped[item.HeaderId] = append(grouped[item.HeaderId], item)
	}

	c.JSON(http.StatusOK, grouped)
}
