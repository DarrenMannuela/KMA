package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	quotationExistsMsg  = "A quotation with this ID already exists"
	quotationOrderedMsg = "This quotation already became an order, so it can't be changed"
	// Someone else saved it after this person opened the form: their lines
	// would be replaced without anyone seeing.
	quotationStaleMsg = "Someone else changed this quotation in the meantime. Refresh the page and try again."
	maxNotesLen       = 5000
	badNotesMsg       = "Notes can be up to 5000 characters"
)

func withLines(db *gorm.DB) *gorm.DB {
	return db.Preload("Items", func(tx *gorm.DB) *gorm.DB { return tx.Order("quotation_items.id") })
}

// GetQuotations lists every quotation with its lines (the list shows each
// one's total).
func GetQuotations(c *gin.Context) {
	list := []dto.Quotation{}
	if err := withLines(Connect()).Find(&list).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, list)
}

func GetQuotationByID(c *gin.Context) {
	var q dto.Quotation
	if err := withLines(Connect()).Where("id = ?", getID(c)).First(&q).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Quotation not found"})
			return
		}
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, q)
}

// quotationLines readies the lines sent: names and sizes trimmed, numbers
// checked by the same rules as an order's items, since that's what they
// become. Unlike an order's, two alike stay two lines: it's a letter, and
// prints as typed.
func quotationLines(id string, sent []dto.QuotationItem) ([]dto.QuotationItem, string) {
	if len(sent) > maxNewOrderLines {
		return nil, "Too many items for one quotation"
	}
	lines := make([]dto.QuotationItem, 0, len(sent))
	for _, l := range sent {
		name := strings.TrimSpace(l.ItemName)
		if name == "" {
			return nil, "An item needs a name"
		}
		if msg := firstError(qtyError(l.Amount), priceError(l.Price)); msg != "" {
			return nil, msg
		}
		lines = append(lines, dto.QuotationItem{QuotationId: id, ItemName: name, Size: strings.TrimSpace(l.Size), Amount: l.Amount, Price: l.Price})
	}
	return lines, ""
}

func notesError(notes *string) string {
	if notes != nil && len([]rune(*notes)) > maxNotesLen {
		return badNotesMsg
	}
	return ""
}

func PostQuotation(c *gin.Context) {
	var q dto.Quotation
	if err := c.ShouldBindBodyWithJSON(&q); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if refuseDocID(c, &q.Id) {
		return
	}
	lines, msg := quotationLines(q.Id, q.Items)
	if msg = firstError(msg, notesError(q.Notes)); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	// A new one is always waiting for an answer: it becomes an order through
	// POST /order.
	q.Items, q.OrderId, q.DeclinedAt = nil, nil, nil
	err := Connect().Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit("Items", "Client", "Order").Create(&q).Error; err != nil {
			return err
		}
		return insert(tx, lines)
	})
	if err != nil {
		createError(c, err, quotationExistsMsg)
		return
	}
	q.Items = lines
	c.JSON(http.StatusCreated, q)
}

// UpdateQuotation saves the fields sent; `items`, when sent, replaces every
// line. With `updated_at` (as it was read) a save over someone else's is
// refused. One that became an order can't be changed: it's what the client
// agreed to.
func UpdateQuotation(c *gin.Context) {
	id := getID(c)
	var raw map[string]json.RawMessage
	var body dto.Quotation
	if c.ShouldBindBodyWithJSON(&raw) != nil || c.ShouldBindBodyWithJSON(&body) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	newId := id
	if _, ok := raw["id"]; ok {
		if refuseDocID(c, &body.Id) {
			return
		}
		newId = body.Id
	}
	lines, msg := quotationLines(newId, body.Items)
	if msg = firstError(msg, notesError(body.Notes)); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	// updated_at every time, so a change to the lines alone counts too.
	updates := map[string]interface{}{"id": newId, "updated_at": time.Now()}
	for col, value := range map[string]interface{}{
		"client_id": body.ClientId, "company": body.Company, "attention": body.Attention, "date": body.Date,
		"valid_until": body.ValidUntil, "notes": body.Notes, "declined_at": body.DeclinedAt,
	} {
		if _, ok := raw[col]; ok {
			updates[col] = value
		}
	}

	var saved dto.Quotation
	err := Connect().Transaction(func(tx *gorm.DB) error {
		var cur dto.Quotation
		if err := tx.Where("id = ?", id).First(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return batchError{http.StatusNotFound, "Quotation not found"}
			}
			return err
		}
		if cur.OrderId != nil {
			return batchError{http.StatusConflict, quotationOrderedMsg}
		}
		if _, ok := raw["updated_at"]; ok && !body.UpdatedAt.Equal(cur.UpdatedAt) {
			return batchError{http.StatusConflict, quotationStaleMsg}
		}
		if newId != id {
			if taken, err := exists(tx, &dto.Quotation{}, newId); err != nil || taken {
				if err != nil {
					return err
				}
				return batchError{http.StatusConflict, quotationExistsMsg}
			}
		}
		// The lines follow a new number by themselves (ON UPDATE CASCADE).
		if err := tx.Model(&dto.Quotation{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		if _, ok := raw["items"]; ok {
			if err := tx.Where("quotation_id = ?", newId).Delete(&dto.QuotationItem{}).Error; err != nil {
				return err
			}
			if err := insert(tx, lines); err != nil {
				return err
			}
		}
		return withLines(tx).Where("id = ?", newId).First(&saved).Error
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusOK, saved)
}

func DeleteQuotation(c *gin.Context) {
	id := getID(c)
	deleteWithTrash(c, "quotation", id, "Quotation not found", func(tx *gorm.DB) (any, error) {
		var q dto.Quotation
		if err := withLines(tx).Where("id = ?", id).First(&q).Error; err != nil {
			return nil, err
		}
		return q, tx.Where("id = ?", id).Delete(&dto.Quotation{}).Error
	})
}

func restoreQuotation(tx *gorm.DB, q dto.Quotation) error {
	if taken, err := exists(tx, &dto.Quotation{}, q.Id); err != nil || taken {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("A quotation %s was added since, so the deleted one can't be put back.", q.Id)}
	}
	var noContact *uint64
	if err := unlinkMissing(tx, &q.ClientId, &noContact); err != nil {
		return err
	}
	if q.OrderId != nil {
		ok, err := exists(tx, &dto.Orders{}, *q.OrderId)
		if err != nil {
			return err
		}
		if !ok {
			q.OrderId = nil
		}
	}
	if err := insert(tx, []dto.Quotation{q}); err != nil {
		return err
	}
	for i := range q.Items {
		q.Items[i].Id, q.Items[i].QuotationId = 0, q.Id
	}
	return insert(tx, q.Items)
}

// takeQuotation marks a quotation as having become the order, once: two
// people turning the same one into an order get one order, not two.
func takeQuotation(tx *gorm.DB, quotationId, orderId string) error {
	var q dto.Quotation
	if err := tx.Where("id = ?", quotationId).First(&q).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return batchError{http.StatusConflict, "This quotation no longer exists. Refresh the page and try again."}
		}
		return err
	}
	if q.OrderId != nil {
		return batchError{http.StatusConflict, fmt.Sprintf("This quotation already became order %s", *q.OrderId)}
	}
	return tx.Model(&dto.Quotation{}).Where("id = ?", quotationId).
		Updates(map[string]interface{}{"order_id": orderId, "declined_at": nil}).Error
}
