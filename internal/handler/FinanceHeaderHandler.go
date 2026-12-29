package handler

import (
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func GetFinanceHeaders(c *gin.Context) {
	var headers []dto.FinanceHeader
	db := Connect()

	if err := db.Find(&headers).Error; err != nil {
		dbError(c, err)
		return
	}

	c.JSON(http.StatusOK, headers)
}

func GetFinanceHeaderByID(c *gin.Context) {
	id := getID(c)
	var header dto.FinanceHeader
	db := Connect()

	if err := db.First(&header, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Finance header not found"})
		return
	}

	c.JSON(http.StatusOK, header)
}
