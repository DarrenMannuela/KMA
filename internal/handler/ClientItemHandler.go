package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetClientItems(c *gin.Context) {
	var items []dto.ClientItem
	db := Connect()

	results := db.Find(&items)
	if results.Error != nil {
		dbError(c, results.Error)
		return
	}

	c.JSON(200, items)
}

// GetClientItemsByClient loads one client's independent catalogue — same
// shape as GetItemsByOrder in ItemHandler.go.
func GetClientItemsByClient(c *gin.Context) {
	clientId := c.Query("client_id")
	var items []dto.ClientItem
	db := Connect()

	result := db.Where("client_id = ?", clientId).Find(&items)
	if result.Error != nil {
		dbError(c, result.Error)
		return
	}
	c.JSON(200, items)
}

func GetClientItemByID(c *gin.Context) {
	id := c.Param("id")
	var item dto.ClientItem
	db := Connect()

	if err := db.Where("id = ?", id).First(&item).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client item not found"})
		return
	}
	c.JSON(http.StatusOK, item)
}

// PostClientItem doesn't upsert: a duplicate catalogue item is always a
// mistake, and idx_client_items_dedupe rejects it.
func PostClientItem(c *gin.Context) {
	var newItem dto.ClientItem
	db := Connect()

	if err := c.ShouldBindBodyWithJSON(&newItem); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	// The photo is only ever set by UploadClientItemPhoto. A photo_path in
	// the request is ignored: it's a path on this server's disk, and
	// deleting the item (or replacing its photo) deletes that file — taken
	// from the request, it could have named any file, the database
	// included.
	newItem.PhotoPath = nil

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := refuseDuplicateClientItem(tx, 0, newItem); err != nil {
			return err
		}
		return tx.Create(&newItem).Error
	})
	if err != nil {
		answerSaveError(c, err, clientItemExistsMsg)
		return
	}
	c.JSON(201, newItem)
}

const clientItemExistsMsg = "This client already has an item with this name and size"

// refuseDuplicateClientItem: one catalogue item per name and size for a
// client, no size counting as one (see duplicateRow; the catalogue batch
// matches the same way).
func refuseDuplicateClientItem(tx *gorm.DB, exceptId uint64, it dto.ClientItem) error {
	dup, err := duplicateRow(tx, &dto.ClientItem{}, exceptId, map[string]any{"client_id": it.ClientId, "item_name": it.ItemName}, optional{"size", it.Size})
	if err != nil {
		return err
	}
	if dup {
		return batchError{http.StatusConflict, clientItemExistsMsg}
	}
	return nil
}

func UpdateClientItem(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.ClientItem
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client item not found"})
		return
	}

	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	var body dto.ClientItem
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	// client_id is deliberately not updatable here: an item's catalogue
	// (and the price history and photo that follow it, since
	// ClientItemPrice has no client_id of its own) belongs to the client
	// it was created under. Relocating it is not a supported operation —
	// CatalogueBatchHandler.go has no equivalent either.
	updates := map[string]interface{}{}
	if _, ok := raw["item_name"]; ok {
		updates["item_name"] = body.ItemName
	}
	if _, ok := raw["size"]; ok {
		updates["size"] = body.Size
	}
	if _, ok := raw["notes"]; ok {
		updates["notes"] = body.Notes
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
			_, name := updates["item_name"]
			_, size := updates["size"]
			if name || size {
				if name {
					cur.ItemName = body.ItemName
				}
				if size {
					cur.Size = body.Size
				}
				if err := refuseDuplicateClientItem(tx, cur.Id, cur); err != nil {
					return err
				}
			}
			return tx.Model(&dto.ClientItem{}).Where("id = ?", cur.Id).Updates(updates).Error
		})
		if err != nil {
			answerSaveError(c, err, clientItemExistsMsg)
			return
		}
	}

	var updated dto.ClientItem
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func DeleteClientItem(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.ClientItem
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client item not found"})
		return
	}

	result := db.Where("id = ?", id).Delete(&dto.ClientItem{})
	if result.Error != nil {
		dbError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client item not found"})
		return
	}
	// The photo goes once the row is gone, so a failed delete never leaves
	// an item pointing at a missing file.
	if existing.PhotoPath != nil {
		removePhotoFile(*existing.PhotoPath)
	}
	c.Status(http.StatusNoContent)
}

const clientItemPhotoDir = "./uploads/client-items"

var allowedPhotoExt = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
}

// photoFilePath turns a stored PhotoPath ("/uploads/client-items/5.png?v=…")
// into a file path, dropping the cache-busting ?v=. ok is false for anything
// not directly in the photo folder (another folder, "..", an absolute path):
// callers then leave the disk alone.
func photoFilePath(photoPath string) (path string, ok bool) {
	p := photoPath
	if u, err := url.Parse(photoPath); err == nil {
		p = u.Path
	}
	name := strings.TrimPrefix(p, "/uploads/client-items/")
	if name == p || name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", false
	}
	return filepath.Join(clientItemPhotoDir, name), true
}

// removePhotoFile deletes the photo a stored PhotoPath points to, if it's
// one of ours.
func removePhotoFile(photoPath string) {
	if path, ok := photoFilePath(photoPath); ok {
		os.Remove(path)
	}
}

// UploadClientItemPhoto saves an item's photo to disk, named by the item's
// id, so a new upload replaces the old file.
func UploadClientItemPhoto(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.ClientItem
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client item not found"})
		return
	}

	file, err := c.FormFile("photo")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No photo file provided (expected form field \"photo\")"})
		return
	}

	// 5MB cap — generous for a product photo, small enough that a
	// handful of accidental full-res camera uploads won't fill the disk.
	const maxPhotoSize = 5 << 20
	if file.Size > maxPhotoSize {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Photo too large (max 5MB)"})
		return
	}

	ext := strings.ToLower(filepath.Ext(file.Filename))
	if !allowedPhotoExt[ext] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unsupported file type — use jpg, jpeg, or png"})
		return
	}
	// What it contains, not just its name: a real JPG or PNG that opens
	// fully, as design photos and catalogue documents are checked.
	if err := checkDocumentFile(file, ext); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := os.MkdirAll(clientItemPhotoDir, 0755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not prepare upload directory"})
		return
	}

	// Named after the item's own id, not the URL's ("05", "5 " find item 5
	// too).
	filename := fmt.Sprintf("%d%s", existing.Id, ext)
	fullPath := filepath.Join(clientItemPhotoDir, filename)
	// A copy: the Update below writes the new path through existing's pointer.
	var oldPhoto string
	if existing.PhotoPath != nil {
		oldPhoto = *existing.PhotoPath
	}

	if err := c.SaveUploadedFile(file, fullPath); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save photo"})
		return
	}

	// ?v=<timestamp> makes browsers fetch the replaced photo.
	photoPath := fmt.Sprintf("/uploads/client-items/%s?v=%d", filename, time.Now().UnixMilli())
	if err := db.Model(&existing).Update("photo_path", photoPath).Error; err != nil {
		dbError(c, err)
		return
	}

	// A photo under another name (a .png swapped for a .jpg) is removed
	// once the new one is saved and recorded, so a failed upload keeps it.
	if oldFullPath, ok := photoFilePath(oldPhoto); ok && oldFullPath != fullPath {
		os.Remove(oldFullPath)
	}

	var updated dto.ClientItem
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "photo saved but the record could not be reloaded"})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// DeleteClientItemPhoto removes just the photo, leaving the catalogue
// item (and its price history) intact — e.g. the client's reference
// image is out of date but the item itself should stay.
func DeleteClientItemPhoto(c *gin.Context) {
	id := c.Param("id")
	db := Connect()

	var existing dto.ClientItem
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Client item not found"})
		return
	}

	if existing.PhotoPath != nil {
		removePhotoFile(*existing.PhotoPath)
	}

	// Map-based Updates (not struct-based) so a nil value is actually
	// written as NULL rather than silently skipped as a Go zero value.
	if err := db.Model(&existing).Updates(map[string]interface{}{"photo_path": nil}).Error; err != nil {
		dbError(c, err)
		return
	}

	var updated dto.ClientItem
	if err := db.Where("id = ?", id).First(&updated).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "photo removed but the record could not be reloaded"})
		return
	}
	c.JSON(http.StatusOK, updated)
}
