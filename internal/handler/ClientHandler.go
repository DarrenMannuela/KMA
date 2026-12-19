package handler

import (
	"encoding/json"
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetClients(c *gin.Context) {
	var clients []dto.Client
	db := Connect()

	results := db.Find(&clients)
	if results.Error != nil {
		dbError(c, results.Error)
		return
	}

	c.JSON(200, clients)
}

func GetClientByID(c *gin.Context) {
	id := c.Param("id")
	var client dto.Client
	db := Connect()

	if err := db.Where("id = ?", id).First(&client).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client not found"})
		return
	}
	c.JSON(http.StatusOK, client)
}

func PostClient(c *gin.Context) {
	var newClient dto.Client
	db := Connect()

	if err := c.ShouldBindBodyWithJSON(&newClient); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	if result := db.Create(&newClient); result.Error != nil {
		createError(c, result.Error, "This client already exists")
		return
	}
	c.JSON(201, newClient)
}

func UpdateClient(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.Client
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client not found"})
		return
	}

	// raw lets us tell "the client sent this field" apart from "the
	// client sent this field as empty/zero" — same pattern as
	// UpdateOrders/UpdateItems.
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	var body dto.Client
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	updates := map[string]interface{}{}
	if _, ok := raw["client_name"]; ok {
		updates["client_name"] = body.ClientName
	}
	if _, ok := raw["address"]; ok {
		updates["address"] = body.Address
	}
	if _, ok := raw["notes"]; ok {
		updates["notes"] = body.Notes
	}

	if len(updates) > 0 {
		res := db.Model(&dto.Client{}).Where("id = ?", existing.Id).Updates(updates)
		if isUniqueViolation(res.Error) {
			c.JSON(http.StatusConflict, gin.H{"error": "This client already exists"})
			return
		}
		if res.Error != nil {
			dbError(c, res.Error)
			return
		}
		// Deleted by someone else since it was read.
		if res.RowsAffected == 0 {
			c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
			return
		}
	}

	var updated dto.Client
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// DeleteClient removes a client with their contacts and catalogue; their
// orders and deliveries stay, unlinked. Kept for Undo (see TrashHandler.go).
func DeleteClient(c *gin.Context) {
	id := c.Param("id")
	deleteWithTrash(c, "client", id, "Client not found", func(tx *gorm.DB) (any, error) {
		snap, err := snapshotClient(tx, id)
		if err != nil {
			return nil, err
		}
		return snap, tx.Where("id = ?", id).Delete(&dto.Client{}).Error
	})
}
