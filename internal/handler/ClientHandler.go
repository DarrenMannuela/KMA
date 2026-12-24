package handler

import (
	"encoding/json"
	"net/http"
	"strings"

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

	newClient.ClientName = tidyName(newClient.ClientName)
	if newClient.ClientName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": clientNameMissing})
		return
	}
	if taken, err := clientNameTaken(db, newClient.ClientName, 0); err != nil {
		dbError(c, err)
		return
	} else if taken {
		c.JSON(http.StatusConflict, gin.H{"error": "This client already exists"})
		return
	}
	if result := db.Create(&newClient); result.Error != nil {
		createError(c, result.Error, "This client already exists")
		return
	}
	c.JSON(201, newClient)
}

// clientNameMissing: a name of only spaces was saved as a client with no
// name, a blank row nobody could pick on an order.
const clientNameMissing = "A client needs a name"

// tidyName drops the spaces around a client's name and squeezes the runs
// inside it to one: a browser shows "PT  ABC " as "PT ABC", so a second
// client typed that way looked like an identical twin in every list.
func tidyName(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

// clientNameTaken says whether another client already has this name,
// ignoring case and spacing (see tidyName): the form upper-cases names, but
// "  PT ABC  " got past as a second PT ABC that looked the same in every
// list. There's no unique index on the name (older data may hold
// duplicates, some saved before the spacing was tidied), so the names are
// compared here, in Go; there are only ever a few hundred clients.
func clientNameTaken(db *gorm.DB, name string, exceptID uint64) (bool, error) {
	var rows []struct {
		Id         uint64
		ClientName string
	}
	if err := db.Model(&dto.Client{}).Select("id, client_name").Where("id <> ?", exceptID).Scan(&rows).Error; err != nil {
		return false, err
	}
	want := strings.ToUpper(tidyName(name))
	for _, r := range rows {
		if strings.ToUpper(tidyName(r.ClientName)) == want {
			return true, nil
		}
	}
	return false, nil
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
		name := tidyName(body.ClientName)
		if name == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": clientNameMissing})
			return
		}
		if taken, err := clientNameTaken(db, name, existing.Id); err != nil {
			dbError(c, err)
			return
		} else if taken {
			c.JSON(http.StatusConflict, gin.H{"error": "This client already exists"})
			return
		}
		updates["client_name"] = name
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
