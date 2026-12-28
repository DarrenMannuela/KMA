package handler

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	deliveryPhotoDir = "./uploads/delivery-photos"
	deliveryPhotoURL = "/uploads/delivery-photos/"
	// The app shrinks a photo before sending it (to well under 1MB); this is
	// for one it couldn't.
	maxDeliveryPhotoSize = 10 << 20
	// Far past a real delivery's paperwork; it only stops a runaway upload.
	maxDeliveryPhotos = 20
)

// GetDeliveryPhotos lists every delivery's photos, or one's with
// ?delivery_id=, oldest first (the order they were taken in). It's rows
// only, a few hundred bytes each, so the delivery list can say which
// deliveries have one.
func GetDeliveryPhotos(c *gin.Context) {
	photos := []dto.DeliveryPhoto{}
	q := Connect().Order("id")
	if id := c.Query("delivery_id"); id != "" {
		q = q.Where("delivery_id = ?", id)
	}
	if err := q.Find(&photos).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, photos)
}

// UploadDeliveryPhoto adds a photo to a delivery: a multipart form with
// delivery_id and photo. (The id is a form field since a delivery's number
// has slashes in it.) The file is checked by what it contains, like a
// design's, and is on disk before its row exists, so a row never points at
// a photo that isn't there.
func UploadDeliveryPhoto(c *gin.Context) {
	db := connectAs(c)
	deliveryId := strings.TrimSpace(c.PostForm("delivery_id"))
	if ok, err := exists(db, &dto.Delivery{}, deliveryId); err != nil || !ok {
		if err != nil {
			dbError(c, err)
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "Delivery not found"})
		return
	}
	file, err := c.FormFile("photo")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No photo provided (expected form field \"photo\")"})
		return
	}
	if file.Size > maxDeliveryPhotoSize {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Photo too large (max 10MB)"})
		return
	}
	ext := strings.ToLower(filepath.Ext(file.Filename))
	if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Use a JPG or PNG photo"})
		return
	}
	if err := checkDocumentFile(file, ext); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := os.MkdirAll(deliveryPhotoDir, 0755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not prepare upload directory"})
		return
	}
	// A name of its own, made up by the system, so two people uploading at
	// once never write the same file.
	f, err := os.CreateTemp(deliveryPhotoDir, time.Now().Format("20060102")+"-*"+ext)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save photo"})
		return
	}
	path := f.Name()
	f.Close()
	if err := c.SaveUploadedFile(file, path); err != nil {
		os.Remove(path)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save photo"})
		return
	}
	// ?v= so browsers keep it for good (see /uploads in main.go).
	now := time.Now()
	photo := dto.DeliveryPhoto{
		DeliveryId: deliveryId,
		PhotoPath:  fmt.Sprintf("%s%s?v=%d", deliveryPhotoURL, filepath.Base(path), now.UnixMilli()),
		UploadedBy: actorOf(c).name,
		UploadedAt: now,
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&dto.DeliveryPhoto{}).Where("delivery_id = ?", deliveryId).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxDeliveryPhotos {
			return batchError{http.StatusConflict, "This delivery already has 20 photos. Delete one first."}
		}
		if err := tx.Omit("Delivery").Create(&photo).Error; err != nil {
			return err
		}
		return record(tx, change{kind: "delivery", recordId: deliveryId, orderId: deliveryOrderPtr(tx, deliveryId), action: "photo_added"})
	})
	if err != nil {
		os.Remove(path)
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusCreated, photo)
}

// DeleteDeliveryPhoto takes a photo off its delivery. It's proof of what a
// client received, so like a delivery's lines it can be put back for 30
// days: the file stays until then (see SweepDeliveryPhotos).
func DeleteDeliveryPhoto(c *gin.Context) {
	id := c.Param("id")
	deleteWithTrash(c, "delivery_photo", id, "Photo not found", func(tx *gorm.DB) (any, error) {
		var photo dto.DeliveryPhoto
		if err := tx.Where("id = ?", id).First(&photo).Error; err != nil {
			return nil, err
		}
		return photo, tx.Delete(&photo).Error
	})
}

func restoreDeliveryPhoto(tx *gorm.DB, photo dto.DeliveryPhoto) error {
	if ok, err := exists(tx, &dto.Delivery{}, photo.DeliveryId); err != nil || !ok {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("Delivery %s no longer exists; put it back first.", photo.DeliveryId)}
	}
	return insert(tx, []dto.DeliveryPhoto{photo})
}

// SweepDeliveryPhotos removes photo files nothing can show again: no row
// names them, and no deleted delivery, order or photo that could still be
// put back does either. Run once as the server starts; a file from the last
// day is left alone, whatever the tables say.
func SweepDeliveryPhotos() {
	files, err := os.ReadDir(deliveryPhotoDir)
	if err != nil {
		return // no photo has ever been uploaded
	}
	db := Connect()
	var paths, trashed []string
	if err := db.Model(&dto.DeliveryPhoto{}).Pluck("photo_path", &paths).Error; err != nil {
		log.Printf("sweeping delivery photos: %v", err)
		return
	}
	if err := db.Model(&dto.DeletedRecord{}).Where("payload LIKE ?", "%"+deliveryPhotoURL+"%").Pluck("payload", &trashed).Error; err != nil {
		log.Printf("sweeping delivery photos: %v", err)
		return
	}
	wanted := strings.Join(append(paths, trashed...), "\n")
	removed := 0
	for _, f := range files {
		info, err := f.Info()
		if err != nil || f.IsDir() || time.Since(info.ModTime()) < 24*time.Hour || strings.Contains(wanted, deliveryPhotoURL+f.Name()) {
			continue
		}
		if os.Remove(filepath.Join(deliveryPhotoDir, f.Name())) == nil {
			removed++
		}
	}
	if removed > 0 {
		log.Printf("Removed %d delivery photos deleted over 30 days ago", removed)
	}
}
