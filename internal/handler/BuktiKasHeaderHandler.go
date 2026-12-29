package handler

import (
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func GetBuktiKasHeaders(c *gin.Context) {
	var headers []dto.BuktiKasHeader
	db := Connect()

	if err := db.Find(&headers).Error; err != nil {
		dbError(c, err)
		return
	}

	c.JSON(http.StatusOK, headers)
}

func GetBuktiKasHeaderByID(c *gin.Context) {
	id := getID(c)
	var header dto.BuktiKasHeader
	db := Connect()

	if err := db.First(&header, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bukti Kas header not found"})
		return
	}

	c.JSON(http.StatusOK, header)
}
