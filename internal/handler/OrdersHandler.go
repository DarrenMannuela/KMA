package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetOrders(c *gin.Context) {
	var orders []dto.Orders
	db := Connect()

	results := db.Find(&orders)
	if results.Error != nil {
		dbError(c, results.Error)
		return
	}

	c.JSON(200, orders)

}

func GetOrderByID(c *gin.Context) {
	id := getID(c)
	var order dto.Orders
	db := Connect()

	if err := db.Where("id = ?", id).First(&order).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}
	c.JSON(http.StatusOK, order)
}

func PostOrders(c *gin.Context) {
	var newOrder dto.Orders
	db := connectAs(c)

	if err := c.ShouldBindBodyWithJSON(&newOrder); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	if refuseDocID(c, &newOrder.Id) {
		return
	}

	// Precheck: two clients suggesting the same next number get a 409, not a 500.
	var conflict dto.Orders
	if err := db.Where("id = ?", newOrder.Id).First(&conflict).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "An order with this ID already exists"})
		return
	}

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&newOrder).Error; err != nil {
			return err
		}
		return record(tx, change{kind: "order", recordId: newOrder.Id, orderId: strPtr(newOrder.Id), action: "created"})
	})
	if err != nil {
		// Two requests can both pass the precheck; the primary key then lets
		// only one in.
		createError(c, err, "An order with this ID already exists")
		return
	}
	c.JSON(201, newOrder)
}

func UpdateOrders(c *gin.Context) {
	id := getID(c)
	var existing dto.Orders
	db := connectAs(c)

	// Find existing record first
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}

	// Which fields this PATCH sends: {"id": …} alone must leave the rest as is.
	// The body is cached, so binding it twice is safe.
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	var body dto.Orders
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	newId := existing.Id
	if _, ok := raw["id"]; ok && body.Id != "" && body.Id != existing.Id {
		if refuseDocID(c, &body.Id) {
			return
		}
		newId = body.Id
	}

	// A new id mustn't collide with another order (ON UPDATE CASCADE only
	// carries a rename along).
	if newId != existing.Id {
		var conflict dto.Orders
		if err := db.Where("id = ?", newId).First(&conflict).Error; err == nil {
			c.JSON(http.StatusConflict, gin.H{"error": "An order with this ID already exists"})
			return
		}
	}

	// Only include a column if the client's JSON actually contained that
	// key — everything else keeps its existing value.
	updates := map[string]interface{}{"id": newId}
	if _, ok := raw["company"]; ok {
		updates["company"] = body.Company
	}
	if _, ok := raw["po_number"]; ok {
		updates["po_number"] = body.PoNumber
	}
	if _, ok := raw["date"]; ok {
		updates["date"] = body.Date
	}
	if _, ok := raw["client_id"]; ok {
		updates["client_id"] = body.ClientId
	}
	if _, ok := raw["client_contact_id"]; ok {
		updates["client_contact_id"] = body.ClientContactId
	}

	// Cancelling (cancelled_at set) or reactivating (cancelled_at null); a
	// reactivated order drops its reason too.
	_, cancelSent := raw["cancelled_at"]
	if cancelSent {
		updates["cancelled_at"] = body.CancelledAt
		if body.CancelledAt == nil {
			updates["cancel_reason"] = nil
		}
	}
	if _, ok := raw["cancel_reason"]; ok && (!cancelSent || body.CancelledAt != nil) {
		updates["cancel_reason"] = body.CancelReason
	}

	// Anchored to the old id, so it renames the row and fires ON UPDATE
	// CASCADE. Cost lines point at an order without a foreign key, so a rename
	// carries them along here, in the same transaction.
	err := db.Transaction(func(tx *gorm.DB) error {
		// The order as it is now, for the history (read under the write
		// lock, so it's what this save changes).
		var before dto.Orders
		if err := tx.Where("id = ?", existing.Id).First(&before).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errChangedElsewhere
			}
			return err
		}
		res := tx.Model(&dto.Orders{}).Where("id = ?", existing.Id).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		// Renamed or deleted by someone else since it was read: nothing
		// was saved, and saying so beats a 500 on the reload below.
		if res.RowsAffected == 0 {
			return errChangedElsewhere
		}
		if newId != existing.Id {
			if err := relinkCosts(tx, existing.Id, &newId); err != nil {
				return err
			}
		}
		if err := recordOrderEdit(tx, before, newId, updates); err != nil {
			return err
		}
		if !cancelSent {
			return nil
		}
		// The order's unpaid invoices follow it: cancelled with it (so they
		// aren't money owed any more), unpaid again when it's reactivated.
		// Paid ones are money received and stay as they are.
		from, to := "unpaid", "cancelled"
		if body.CancelledAt == nil {
			from, to = "cancelled", "unpaid"
		}
		var following []dto.Invoice
		if err := tx.Select("id", "order_id", "status").Where("order_id = ? AND status = ?", newId, from).Find(&following).Error; err != nil {
			return err
		}
		if len(following) == 0 {
			return nil
		}
		if err := tx.Model(&dto.Invoice{}).Where("order_id = ? AND status = ?", newId, from).Update("status", to).Error; err != nil {
			return err
		}
		// Each invoice's history says it went with its order.
		action := "cancelled"
		if body.CancelledAt == nil {
			action = "reactivated"
		}
		for _, inv := range following {
			if err := record(tx, change{kind: "invoice", recordId: inv.Id, orderId: strPtr(newId), action: action}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "An order with this ID already exists"})
			return
		}
		// A client or contact deleted meanwhile is a missing link (400).
		answerTxError(c, err)
		return
	}

	// Return the actual merged record, not just whatever partial fields
	// the client happened to send.
	var updated dto.Orders
	if err := db.Where("id = ?", newId).First(&updated).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// recordOrderEdit writes an order edit to its history: a new number, a
// cancellation or reactivation, and the other fields that changed, each
// its own entry.
func recordOrderEdit(tx *gorm.DB, before dto.Orders, newId string, updates map[string]interface{}) error {
	var after dto.Orders
	if err := tx.Where("id = ?", newId).First(&after).Error; err != nil {
		return err
	}
	if newId != before.Id {
		if err := moveHistory(tx, "order", before.Id, newId); err != nil {
			return err
		}
		if err := record(tx, renamed("order", before.Id, newId, strPtr(newId))); err != nil {
			return err
		}
	}
	switch {
	case before.CancelledAt == nil && after.CancelledAt != nil:
		ch := change{kind: "order", recordId: newId, orderId: strPtr(newId), action: "cancelled"}
		if after.CancelReason != nil && *after.CancelReason != "" {
			ch.changes = changedFields(dto.Orders{}, after, "cancel_reason")
		}
		if err := record(tx, ch); err != nil {
			return err
		}
	case before.CancelledAt != nil && after.CancelledAt == nil:
		if err := record(tx, change{kind: "order", recordId: newId, orderId: strPtr(newId), action: "reactivated"}); err != nil {
			return err
		}
	}
	// A new reason on an order that stays cancelled is an ordinary edit;
	// otherwise the reason belongs to the cancellation above.
	stillCancelled := before.CancelledAt != nil && after.CancelledAt != nil
	cols := []string{}
	for col := range updates {
		switch {
		case col == "id" || col == "cancelled_at":
		case col == "cancel_reason" && !stillCancelled:
		default:
			cols = append(cols, col)
		}
	}
	return record(tx, change{kind: "order", recordId: newId, orderId: strPtr(newId), action: "updated",
		changes: namedClients(tx, changedFields(before, after, cols...))})
}

// DeleteOrders removes an order with its items, invoices and deliveries; its
// Kas Bon lines stay, unlinked. Everything removed is kept for Undo (see
// TrashHandler.go).
func DeleteOrders(c *gin.Context) {
	id := getID(c)
	deleteWithTrash(c, "order", id, "Order not found", func(tx *gorm.DB) (any, error) {
		snap, err := snapshotOrder(tx, id)
		if err != nil {
			return nil, err
		}
		if err := tx.Where("id = ?", id).Delete(&dto.Orders{}).Error; err != nil {
			return nil, err
		}
		// The invoices' formatting goes with them (kept in the snapshot for
		// Undo); Bukti Kas lines that paid them stay, no longer pointing at them.
		for _, inv := range snap.Invoices {
			if err := tx.Where("invoice_id = ?", inv.Id).Delete(&dto.InvoiceSheet{}).Error; err != nil {
				return nil, err
			}
			if err := tx.Model(&dto.BuktiKasItem{}).Where("invoice_id = ?", inv.Id).Update("invoice_id", nil).Error; err != nil {
				return nil, err
			}
		}
		return snap, relinkCosts(tx, id, nil) // the costs stay, unlinked
	})
}

// relinkCosts moves every cost line (and Bukti Kas line) linked to order
// `from` to order `to` (nil unlinks them).
func relinkCosts(tx *gorm.DB, from string, to *string) error {
	for _, model := range []interface{}{&dto.ProductionItem{}, &dto.OperationItem{}, &dto.BuktiKasItem{}} {
		if err := tx.Model(model).Where("order_id = ?", from).Update("order_id", to).Error; err != nil {
			return err
		}
	}
	return nil
}
