package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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

	// A repeat order, or one from a quotation, arrives with its items, saved
	// with it or not at all.
	var with struct {
		Items       []dto.Items `json:"items"`
		QuotationId string      `json:"quotation_id"`
	}
	if err := c.ShouldBindBodyWithJSON(&with); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	lines, msg := newOrderLines(newOrder.Id, with.Items)
	if msg = firstError(msg, workSheetError(newOrder)); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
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
		if len(lines) > 0 {
			if err := tx.Omit("Orders").Create(&lines).Error; err != nil {
				return err
			}
		}
		ch := change{kind: "order", recordId: newOrder.Id, orderId: strPtr(newOrder.Id), action: "created"}
		if with.QuotationId != "" {
			if err := takeQuotation(tx, with.QuotationId, newOrder.Id); err != nil {
				return err
			}
			from, _ := json.Marshal(with.QuotationId)
			ch.changes = []fieldChange{{Field: "quotation", From: json.RawMessage("null"), To: from}}
		}
		return record(tx, ch)
	})
	var refused batchError
	if errors.As(err, &refused) {
		c.JSON(refused.status, gin.H{"error": refused.msg})
		return
	}
	if err != nil {
		// Two requests can both pass the precheck; the primary key then lets
		// only one in.
		createError(c, err, "An order with this ID already exists")
		return
	}
	c.JSON(201, newOrder)
}

// workSheetError checks what an order's work sheet (SPK) holds.
func workSheetError(o dto.Orders) string {
	if len(o.WorkDesigns) > 50 {
		return "Too many designs for one work sheet"
	}
	return notesError(o.WorkNotes)
}

// maxNewOrderLines is far past any real order; it only stops a runaway
// request.
const maxNewOrderLines = 500

// newOrderLines readies the items a new order arrives with: checked like
// PostItems checks one, sub_total worked out here, and the same item, size
// and price sent twice joined into one line (the table keeps them unique).
// msg says what's wrong, or is empty.
func newOrderLines(orderId string, sent []dto.Items) (lines []dto.Items, msg string) {
	if len(sent) > maxNewOrderLines {
		return nil, "Too many items for one order"
	}
	type key struct {
		name, size string
		price      int64
	}
	at := map[key]int{}
	for _, it := range sent {
		name := strings.TrimSpace(it.ItemName)
		if name == "" {
			return nil, "An item needs a name"
		}
		size := ""
		if it.Size != nil {
			size = *it.Size
		}
		k := key{name, size, it.Price}
		i, seen := at[k]
		if !seen {
			i = len(lines)
			at[k] = i
			lines = append(lines, dto.Items{OrderId: orderId, ItemName: name, Size: strPtr(size), Price: it.Price})
		}
		if m := firstError(qtyError(it.Amount), priceError(it.Price), qtyError(lines[i].Amount+it.Amount)); m != "" {
			return nil, m
		}
		lines[i].Amount += it.Amount
		lines[i].SubTotal = int64(lines[i].Amount) * lines[i].Price
	}
	return lines, ""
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

	if msg := workSheetError(body); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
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
	// null takes the deadline off again.
	if _, ok := raw["deadline"]; ok {
		updates["deadline"] = body.Deadline
	}
	// Marked delivered (or, with null, not delivered after all).
	_, deliveredSent := raw["delivered_at"]
	if deliveredSent {
		updates["delivered_at"] = body.DeliveredAt
	}
	if _, ok := raw["work_notes"]; ok {
		updates["work_notes"] = body.WorkNotes
	}
	if _, ok := raw["work_designs"]; ok {
		updates["work_designs"] = body.WorkDesigns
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
		// A cancelled order isn't delivered (as in PostDelivery); taking the
		// mark off one is fine.
		if deliveredSent && body.DeliveredAt != nil {
			cancelled := before.CancelledAt != nil
			if cancelSent {
				cancelled = body.CancelledAt != nil
			}
			if cancelled {
				return cancelledOrderError{existing.Id}
			}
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
		if body.CancelledAt != nil {
			return nil
		}
		// Unpaid again, each is paid if its Bukti Kas lines now cover it
		// (lines kept while it was cancelled, after a discount, say).
		return reconcileOrderPayments(tx, newId)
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
		changes: namedDesigns(tx, namedClients(tx, changedFields(before, after, cols...)))})
}

// namedDesigns shows the work sheet's designs by name rather than number.
func namedDesigns(tx *gorm.DB, changes []fieldChange) []fieldChange {
	names := func(raw json.RawMessage) json.RawMessage {
		var ids []uint64
		if json.Unmarshal(raw, &ids) != nil || len(ids) == 0 {
			return json.RawMessage("null")
		}
		var found []string
		if err := tx.Model(&dto.SupplierDesign{}).Where("id IN ?", ids).Order("name").Pluck("name", &found).Error; err != nil || len(found) == 0 {
			return json.RawMessage("null")
		}
		b, _ := json.Marshal(strings.Join(found, ", "))
		return b
	}
	out := changes[:0]
	for _, f := range changes {
		if f.Field == "work_designs" {
			f.From, f.To = names(f.From), names(f.To)
			// "Nobody chose" to "none on purpose" reads the same.
			if string(f.From) == string(f.To) {
				continue
			}
		}
		out = append(out, f)
	}
	return out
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
