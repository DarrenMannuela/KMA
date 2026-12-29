package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetSupplierMaterials(c *gin.Context) {
	var items []dto.SupplierMaterial
	db := Connect()

	if result := db.Find(&items); result.Error != nil {
		dbError(c, result.Error)
		return
	}
	c.JSON(http.StatusOK, items)
}

// GetSupplierMaterialsBySupplier loads one supplier's own catalogue — same
// shape as GetClientItemsByClient.
func GetSupplierMaterialsBySupplier(c *gin.Context) {
	supplierId := c.Query("supplier_id")
	var items []dto.SupplierMaterial
	db := Connect()

	if result := db.Where("supplier_id = ?", supplierId).Find(&items); result.Error != nil {
		dbError(c, result.Error)
		return
	}
	c.JSON(http.StatusOK, items)
}

func GetSupplierMaterialByID(c *gin.Context) {
	id := c.Param("id")
	var item dto.SupplierMaterial
	db := Connect()

	if err := db.Where("id = ?", id).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Supplier material not found"})
		return
	}
	c.JSON(http.StatusOK, item)
}

// PostSupplierMaterial doesn't upsert: a duplicate (supplier_id, name) is
// always a mistake, and idx_supplier_materials_dedupe rejects it.
func PostSupplierMaterial(c *gin.Context) {
	var newItem dto.SupplierMaterial
	db := Connect()

	if err := c.ShouldBindBodyWithJSON(&newItem); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if newItem.SupplierId == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "supplier_id is required"})
		return
	}
	if err := db.Where("id = ?", newItem.SupplierId).First(&dto.Supplier{}).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No supplier with that id"})
		return
	}

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := refuseDuplicateMaterial(tx, 0, newItem); err != nil {
			return err
		}
		return tx.Create(&newItem).Error
	})
	if err != nil {
		answerSaveError(c, err, materialExistsMsg)
		return
	}
	c.JSON(http.StatusCreated, newItem)
}

const materialExistsMsg = "This supplier already has a material with this name and brand"

// refuseDuplicateMaterial: one material per name and brand for a supplier,
// no brand counting as one (see duplicateRow).
func refuseDuplicateMaterial(tx *gorm.DB, exceptId uint64, m dto.SupplierMaterial) error {
	dup, err := duplicateRow(tx, &dto.SupplierMaterial{}, exceptId, map[string]any{"supplier_id": m.SupplierId, "name": m.Name}, optional{"brand", m.Brand})
	if err != nil {
		return err
	}
	if dup {
		return batchError{http.StatusConflict, materialExistsMsg}
	}
	return nil
}

func UpdateSupplierMaterial(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.SupplierMaterial
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Supplier material not found"})
		return
	}

	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	var body dto.SupplierMaterial
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	// supplier_id is deliberately not updatable here — same reasoning as
	// ClientItem.client_id: a material's colours have no supplier_id of
	// their own, so relocating it isn't a supported operation.
	updates := map[string]interface{}{}
	for _, f := range []string{"name", "brand", "composition", "used_for", "width_cm", "roll_yards", "price"} {
		if _, ok := raw[f]; !ok {
			continue
		}
		switch f {
		case "name":
			updates["name"] = body.Name
		case "brand":
			updates["brand"] = body.Brand
		case "composition":
			updates["composition"] = body.Composition
		case "used_for":
			updates["used_for"] = body.UsedFor
		case "width_cm":
			updates["width_cm"] = body.WidthCm
		case "roll_yards":
			updates["roll_yards"] = body.RollYards
		case "price":
			updates["price"] = body.Price
		}
	}

	if len(updates) > 0 {
		err := db.Transaction(func(tx *gorm.DB) error {
			cur := existing
			if err := tx.Where("id = ?", existing.Id).First(&cur).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errChangedElsewhere
				}
				return err
			}
			_, name := updates["name"]
			_, brand := updates["brand"]
			if name || brand {
				if name {
					cur.Name = body.Name
				}
				if brand {
					cur.Brand = body.Brand
				}
				if err := refuseDuplicateMaterial(tx, cur.Id, cur); err != nil {
					return err
				}
			}
			return tx.Model(&dto.SupplierMaterial{}).Where("id = ?", cur.Id).Updates(updates).Error
		})
		if err != nil {
			answerSaveError(c, err, materialExistsMsg)
			return
		}
	}

	var updated dto.SupplierMaterial
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// DeleteSupplierMaterial also removes its colours (FK cascade).
func DeleteSupplierMaterial(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	result := db.Where("id = ?", id).Delete(&dto.SupplierMaterial{})
	if result.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Delete failed"})
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Supplier material not found"})
		return
	}
	c.Status(http.StatusNoContent)
}
