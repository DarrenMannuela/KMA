package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Formatting for a long invoice (every cell of 40 lines) stays well under this.
const maxInvoiceSheetBytes = 64 << 10

type invoiceSheetResponse struct {
	InvoiceId string          `json:"invoice_id"`
	Settings  json.RawMessage `json:"settings"`
	UpdatedAt *time.Time      `json:"updated_at"`
}

// GetInvoiceSheet answers ?invoice_id=… with the saved layout, or settings
// null when the invoice still has the defaults. (A query parameter, not a
// path segment: invoice ids contain slashes.)
func GetInvoiceSheet(c *gin.Context) {
	id := strings.TrimSpace(c.Query("invoice_id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invoice_id query param is required"})
		return
	}
	var row dto.InvoiceSheet
	err := Connect().Where("invoice_id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusOK, invoiceSheetResponse{InvoiceId: id, Settings: json.RawMessage("null")})
		return
	}
	if err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, invoiceSheetResponse{InvoiceId: id, Settings: json.RawMessage(row.Settings), UpdatedAt: &row.UpdatedAt})
}

// PutInvoiceSheet saves ?invoice_id=…'s layout for everyone:
// {"settings": {...}, "base": "<updated_at it was based on>" | null}.
// With "base", the save only goes through if the layout is still the one
// the editor loaded (null: none saved yet); otherwise it answers 409 with
// the layout as it is now, so one person's formatting doesn't silently
// wipe another's. Without "base" (older pages) it saves as before.
func PutInvoiceSheet(c *gin.Context) {
	id := strings.TrimSpace(c.Query("invoice_id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invoice_id query param is required"})
		return
	}
	db := connectAs(c)
	var body struct {
		Settings json.RawMessage `json:"settings"`
		Base     json.RawMessage `json:"base"`
	}
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	settings := bytes.TrimSpace(body.Settings)
	var asObject map[string]any
	if len(settings) == 0 || settings[0] != '{' || json.Unmarshal(settings, &asObject) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "settings must be an object"})
		return
	}
	if len(settings) > maxInvoiceSheetBytes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "settings are too large"})
		return
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, settings); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "settings must be an object"})
		return
	}
	checkBase := len(body.Base) > 0
	var base *time.Time
	if checkBase && string(body.Base) != "null" {
		var t time.Time
		if err := json.Unmarshal(body.Base, &t); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
			return
		}
		base = &t
	}

	// The invoice check and the write share one transaction (it holds the
	// write lock from its start): a save landing just after the invoice was
	// deleted is refused instead of leaving a layout with no invoice.
	resp := invoiceSheetResponse{InvoiceId: id, Settings: json.RawMessage("null")}
	var conflict *invoiceSheetResponse
	errConflict := errors.New("layout changed")
	err := db.Transaction(func(tx *gorm.DB) error {
		if ok, err := exists(tx, &dto.Invoice{}, id); err != nil || !ok {
			if err != nil {
				return err
			}
			return batchError{http.StatusNotFound, "No invoice with that id"}
		}
		if checkBase {
			var cur dto.InvoiceSheet
			err := tx.Where("invoice_id = ?", id).First(&cur).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			found := err == nil
			same := (!found && base == nil) || (found && base != nil && cur.UpdatedAt.Equal(*base))
			if !same {
				conflict = &invoiceSheetResponse{InvoiceId: id, Settings: json.RawMessage("null")}
				if found {
					conflict.Settings = json.RawMessage(cur.Settings)
					conflict.UpdatedAt = &cur.UpdatedAt
				}
				return errConflict
			}
		}
		// One entry per stretch of formatting (record folds a person's
		// saves a moment apart together).
		var orderId string
		if err := tx.Model(&dto.Invoice{}).Where("id = ?", id).Pluck("order_id", &orderId).Error; err != nil {
			return err
		}
		if err := record(tx, change{kind: "invoice", recordId: id, orderId: strPtr(orderId), action: "formatted"}); err != nil {
			return err
		}
		// Nothing set (every part empty, e.g. after Clear all formatting):
		// the invoice is back to the defaults, so its row goes rather than
		// storing an empty layout.
		if allEmpty(asObject) {
			return tx.Where("invoice_id = ?", id).Delete(&dto.InvoiceSheet{}).Error
		}
		row := dto.InvoiceSheet{InvoiceId: id, Settings: compact.String(), UpdatedAt: time.Now()}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "invoice_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"settings", "updated_at"}),
		}).Create(&row).Error; err != nil {
			return err
		}
		resp.Settings = json.RawMessage(row.Settings)
		resp.UpdatedAt = &row.UpdatedAt
		return nil
	})
	switch {
	case errors.Is(err, errConflict):
		c.JSON(http.StatusConflict, gin.H{
			"error":      "Someone else changed this invoice's formatting meanwhile. Their version is shown now; make your change again.",
			"settings":   conflict.Settings,
			"updated_at": conflict.UpdatedAt,
		})
	case err != nil:
		answerTxError(c, err)
	default:
		c.JSON(http.StatusOK, resp)
	}
}

// allEmpty says whether every part of a layout is unset: null, "", or an
// empty object or list.
func allEmpty(settings map[string]any) bool {
	for _, v := range settings {
		switch x := v.(type) {
		case nil:
		case string:
			if x != "" {
				return false
			}
		case map[string]any:
			if len(x) > 0 {
				return false
			}
		case []any:
			if len(x) > 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
