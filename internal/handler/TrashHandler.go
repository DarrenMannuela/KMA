package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// How long a deleted record can still be put back.
const trashKeep = 30 * 24 * time.Hour

// The frontend reads this header off a delete's 204 to offer Undo.
const restoreHeader = "X-Restore-Id"

// What each delete removes, captured just before it does.

type orderSnapshot struct {
	Order           dto.Orders         `json:"order"`
	Items           []dto.Items        `json:"items"`
	Invoices        []dto.Invoice      `json:"invoices"`
	InvoiceSheets   []savedSheet       `json:"invoice_sheets,omitempty"` // their print-page formatting
	Deliveries      []dto.Delivery     `json:"deliveries"`
	DeliveryItems   []dto.DeliveryItem `json:"delivery_items"`
	ProductionLinks []uint             `json:"production_links"` // Kas Bon lines the delete unlinked
	OperationLinks  []uint             `json:"operation_links"`
	BuktiKasLinks   []uint             `json:"bukti_kas_links,omitempty"` // Bukti Kas lines the delete unlinked
	PaidBy          []paidLink         `json:"paid_by,omitempty"`         // Bukti Kas lines that paid its invoices

	DeliveryPhotos []dto.DeliveryPhoto `json:"delivery_photos,omitempty"` // of its deliveries; the files stay on disk
	QuotationLinks []string            `json:"quotation_links,omitempty"` // the quotation it came from, waiting again meanwhile
	ReminderLinks  []uint64            `json:"reminder_links,omitempty"`  // reminders about it, which stay without it
}

type invoiceSnapshot struct {
	Invoice dto.Invoice `json:"invoice"`
	Sheet   *savedSheet `json:"sheet,omitempty"`   // its print-page formatting, if any
	PaidBy  []paidLink  `json:"paid_by,omitempty"` // Bukti Kas lines that paid it
}

// paidLink is a Bukti Kas line that paid an invoice. Deleting the invoice
// unlinks the line (the cash still came in); Undo links it back, so the
// invoice comes back paid by it rather than paid with nothing behind it.
type paidLink struct {
	Line      uint   `json:"line"`
	InvoiceId string `json:"invoice_id"`
}

func paidLinksOf(tx *gorm.DB, invoiceIds []string) ([]paidLink, error) {
	if len(invoiceIds) == 0 {
		return nil, nil
	}
	var rows []dto.BuktiKasItem
	if err := tx.Select("id", "invoice_id").Where("invoice_id IN ?", invoiceIds).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]paidLink, 0, len(rows))
	for _, r := range rows {
		if r.InvoiceId != nil {
			out = append(out, paidLink{Line: r.Id, InvoiceId: *r.InvoiceId})
		}
	}
	return out, nil
}

// relinkPaid points the lines back at their invoices — only lines still
// unlinked and on no order or the invoice's (one linked or moved elsewhere
// since keeps that) — then sets each invoice paid or unpaid from what links
// it now.
func relinkPaid(tx *gorm.DB, links []paidLink) error {
	if len(links) == 0 {
		return nil
	}
	touched := map[string]bool{}
	for _, l := range links {
		var orderIds []string
		if err := tx.Model(&dto.Invoice{}).Where("id = ?", l.InvoiceId).Pluck("order_id", &orderIds).Error; err != nil {
			return err
		}
		if len(orderIds) == 0 {
			continue
		}
		// A line's order is its invoice's (checkInvoiceLink).
		if err := tx.Model(&dto.BuktiKasItem{}).Where("id = ? AND invoice_id IS NULL AND (order_id IS NULL OR order_id = ?)", l.Line, orderIds[0]).
			Updates(map[string]any{"invoice_id": l.InvoiceId, "order_id": orderIds[0]}).Error; err != nil {
			return err
		}
		touched[l.InvoiceId] = true
	}
	return reconcileInvoicePayments(tx, touched)
}

// savedSheet is an invoice's formatting as a snapshot keeps it (dto.InvoiceSheet
// leaves its settings out of JSON, so it can't be stored as is).
type savedSheet struct {
	InvoiceId string    `json:"invoice_id"`
	Settings  string    `json:"settings"`
	UpdatedAt time.Time `json:"updated_at"`
}

func sheetsOf(tx *gorm.DB, ids []string) ([]savedSheet, error) {
	var rows []dto.InvoiceSheet
	if err := tx.Where("invoice_id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]savedSheet, len(rows))
	for i, r := range rows {
		out[i] = savedSheet{InvoiceId: r.InvoiceId, Settings: r.Settings, UpdatedAt: r.UpdatedAt}
	}
	return out, nil
}

type deliverySnapshot struct {
	Delivery dto.Delivery       `json:"delivery"`
	Items    []dto.DeliveryItem `json:"items"`

	Photos []dto.DeliveryPhoto `json:"photos,omitempty"` // the files stay on disk
}

// An order or delivery that pointed at the deleted client (SET NULL on delete).
type clientLink struct {
	Id        string  `json:"id"`
	ContactId *uint64 `json:"contact_id"`
}

type clientSnapshot struct {
	Client     dto.Client            `json:"client"`
	Contacts   []dto.ClientContact   `json:"contacts"`
	Items      []dto.ClientItem      `json:"items"`
	Prices     []dto.ClientItemPrice `json:"prices"`
	Orders     []clientLink          `json:"orders"`
	Deliveries []clientLink          `json:"deliveries"`
	Quotations []string              `json:"quotations,omitempty"`
}

type supplierSnapshot struct {
	Supplier  dto.Supplier                `json:"supplier"`
	Materials []dto.SupplierMaterial      `json:"materials"`
	Colors    []dto.SupplierMaterialColor `json:"colors"`
	Documents []dto.SupplierDocument      `json:"documents"`
	Designs   []dto.SupplierDesign        `json:"designs"`
}

// restoreConflict is a restore that would clash with what's there now; its
// message is shown to the user as is.
type restoreConflict struct{ msg string }

func (e restoreConflict) Error() string { return e.msg }

// deleteRefused is a delete that something still depends on; answered 409
// with its message shown as is, nothing removed.
type deleteRefused struct{ msg string }

func (e deleteRefused) Error() string { return e.msg }

func snapshotOrder(tx *gorm.DB, id string) (orderSnapshot, error) {
	var s orderSnapshot
	if err := tx.Where("id = ?", id).First(&s.Order).Error; err != nil {
		return s, err
	}
	if err := tx.Where("order_id = ?", id).Find(&s.Items).Error; err != nil {
		return s, err
	}
	if err := tx.Where("order_id = ?", id).Find(&s.Invoices).Error; err != nil {
		return s, err
	}
	if len(s.Invoices) > 0 {
		ids := make([]string, len(s.Invoices))
		for i, inv := range s.Invoices {
			ids[i] = inv.Id
		}
		sheets, err := sheetsOf(tx, ids)
		if err != nil {
			return s, err
		}
		s.InvoiceSheets = sheets
		paid, err := paidLinksOf(tx, ids)
		if err != nil {
			return s, err
		}
		s.PaidBy = paid
	}
	if err := tx.Where("order_id = ?", id).Find(&s.Deliveries).Error; err != nil {
		return s, err
	}
	if len(s.Deliveries) > 0 {
		ids := make([]string, len(s.Deliveries))
		for i, d := range s.Deliveries {
			ids[i] = d.Id
		}
		if err := tx.Where("delivery_id IN ?", ids).Find(&s.DeliveryItems).Error; err != nil {
			return s, err
		}
		if err := tx.Where("delivery_id IN ?", ids).Find(&s.DeliveryPhotos).Error; err != nil {
			return s, err
		}
	}
	if err := tx.Model(&dto.ProductionItem{}).Where("order_id = ?", id).Pluck("id", &s.ProductionLinks).Error; err != nil {
		return s, err
	}
	if err := tx.Model(&dto.OperationItem{}).Where("order_id = ?", id).Pluck("id", &s.OperationLinks).Error; err != nil {
		return s, err
	}
	if err := tx.Model(&dto.Quotation{}).Where("order_id = ?", id).Pluck("id", &s.QuotationLinks).Error; err != nil {
		return s, err
	}
	if err := tx.Model(&dto.Reminder{}).Where("order_id = ?", id).Pluck("id", &s.ReminderLinks).Error; err != nil {
		return s, err
	}
	err := tx.Model(&dto.BuktiKasItem{}).Where("order_id = ?", id).Pluck("id", &s.BuktiKasLinks).Error
	return s, err
}

func snapshotInvoice(tx *gorm.DB, id string) (invoiceSnapshot, error) {
	var s invoiceSnapshot
	if err := tx.Where("id = ?", id).First(&s.Invoice).Error; err != nil {
		return s, err
	}
	paid, err := paidLinksOf(tx, []string{id})
	if err != nil {
		return s, err
	}
	s.PaidBy = paid
	sheets, err := sheetsOf(tx, []string{id})
	if err != nil {
		return s, err
	}
	if len(sheets) > 0 {
		s.Sheet = &sheets[0]
	}
	return s, nil
}

// putSheets brings back deleted invoices' formatting, replacing any an
// invoice of the same id was given since.
func putSheets(tx *gorm.DB, sheets []savedSheet) error {
	rows := make([]dto.InvoiceSheet, len(sheets))
	for i, sh := range sheets {
		if err := tx.Where("invoice_id = ?", sh.InvoiceId).Delete(&dto.InvoiceSheet{}).Error; err != nil {
			return err
		}
		rows[i] = dto.InvoiceSheet{InvoiceId: sh.InvoiceId, Settings: sh.Settings, UpdatedAt: sh.UpdatedAt}
	}
	return insert(tx, rows)
}

func snapshotDelivery(tx *gorm.DB, id string) (deliverySnapshot, error) {
	var s deliverySnapshot
	if err := tx.Where("id = ?", id).First(&s.Delivery).Error; err != nil {
		return s, err
	}
	if err := tx.Where("delivery_id = ?", id).Find(&s.Items).Error; err != nil {
		return s, err
	}
	err := tx.Where("delivery_id = ?", id).Find(&s.Photos).Error
	return s, err
}

func snapshotClient(tx *gorm.DB, id string) (clientSnapshot, error) {
	var s clientSnapshot
	if err := tx.Where("id = ?", id).First(&s.Client).Error; err != nil {
		return s, err
	}
	if err := tx.Where("client_id = ?", id).Find(&s.Contacts).Error; err != nil {
		return s, err
	}
	if err := tx.Where("client_id = ?", id).Find(&s.Items).Error; err != nil {
		return s, err
	}
	if len(s.Items) > 0 {
		ids := make([]uint64, len(s.Items))
		for i, it := range s.Items {
			ids[i] = it.Id
		}
		if err := tx.Where("client_item_id IN ?", ids).Find(&s.Prices).Error; err != nil {
			return s, err
		}
	}
	var orders []dto.Orders
	if err := tx.Where("client_id = ?", id).Find(&orders).Error; err != nil {
		return s, err
	}
	for _, o := range orders {
		s.Orders = append(s.Orders, clientLink{Id: o.Id, ContactId: o.ClientContactId})
	}
	var deliveries []dto.Delivery
	if err := tx.Where("client_id = ?", id).Find(&deliveries).Error; err != nil {
		return s, err
	}
	for _, d := range deliveries {
		s.Deliveries = append(s.Deliveries, clientLink{Id: d.Id, ContactId: d.ClientContactId})
	}
	err := tx.Model(&dto.Quotation{}).Where("client_id = ?", id).Pluck("id", &s.Quotations).Error
	return s, err
}

func snapshotSupplier(tx *gorm.DB, id string) (supplierSnapshot, error) {
	var s supplierSnapshot
	if err := tx.Where("id = ?", id).First(&s.Supplier).Error; err != nil {
		return s, err
	}
	if err := tx.Where("supplier_id = ?", id).Find(&s.Materials).Error; err != nil {
		return s, err
	}
	if len(s.Materials) > 0 {
		ids := make([]uint64, len(s.Materials))
		for i, m := range s.Materials {
			ids[i] = m.Id
		}
		if err := tx.Where("supplier_material_id IN ?", ids).Find(&s.Colors).Error; err != nil {
			return s, err
		}
	}
	if err := tx.Where("supplier_id = ?", id).Find(&s.Documents).Error; err != nil {
		return s, err
	}
	// Their photo files stay on disk with the row gone, so a restore finds them.
	err := tx.Where("supplier_id = ?", id).Find(&s.Designs).Error
	return s, err
}

// trash stores a delete's snapshot and drops anything past trashKeep.
func trash(tx *gorm.DB, kind, recordId string, snapshot any) (uint64, error) {
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return 0, err
	}
	rec := dto.DeletedRecord{Kind: kind, RecordId: recordId, Payload: string(payload), TrashedAt: time.Now()}
	if err := tx.Create(&rec).Error; err != nil {
		return 0, err
	}
	if err := tx.Where("trashed_at < ?", time.Now().Add(-trashKeep)).Delete(&dto.DeletedRecord{}).Error; err != nil {
		return 0, err
	}
	return rec.Id, nil
}

// deleteWithTrash runs one delete as: snapshot, delete, keep the snapshot,
// all in one transaction. A record that isn't there is a 404, as before; a
// delete that worked is still a 204, now carrying the restore id.
func deleteWithTrash(c *gin.Context, kind, id, notFound string, remove func(tx *gorm.DB) (any, error)) {
	var restoreId uint64
	err := connectAs(c).Transaction(func(tx *gorm.DB) error {
		snap, err := remove(tx)
		if err != nil {
			return err
		}
		restoreId, err = trash(tx, kind, id, snap)
		if err != nil {
			return err
		}
		return recordDelete(tx, snap)
	})
	var refused deleteRefused
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": notFound})
	case errors.As(err, &refused):
		c.JSON(http.StatusConflict, gin.H{"error": refused.msg})
	case err != nil:
		dbError(c, err)
	default:
		c.Header(restoreHeader, strconv.FormatUint(restoreId, 10))
		c.Status(http.StatusNoContent)
	}
}

// recordDelete writes a delete to the history of what it belongs to: an
// order, invoice or delivery's own, or a delivery line's delivery. (Clients
// suppliers and quotations have no history.)
func recordDelete(tx *gorm.DB, snap any) error {
	switch s := snap.(type) {
	case orderSnapshot:
		return record(tx, change{kind: "order", recordId: s.Order.Id, orderId: strPtr(s.Order.Id), action: "deleted"})
	case invoiceSnapshot:
		return record(tx, change{kind: "invoice", recordId: s.Invoice.Id, orderId: strPtr(s.Invoice.OrderId), action: "deleted"})
	case deliverySnapshot:
		return record(tx, change{kind: "delivery", recordId: s.Delivery.Id, orderId: s.Delivery.OrderId, action: "deleted"})
	case dto.DeliveryItem:
		return record(tx, change{kind: "delivery", recordId: s.DeliveryId, orderId: deliveryOrderPtr(tx, s.DeliveryId), action: "line_removed",
			subject: lineLabel(s.ItemName, s.Size), changes: valuesOf(s, false, "amount", "box_number")})
	case dto.DeliveryPhoto:
		return record(tx, change{kind: "delivery", recordId: s.DeliveryId, orderId: deliveryOrderPtr(tx, s.DeliveryId), action: "photo_removed"})
	}
	return nil
}

// recordRestore writes an Undo to the history of what came back.
func recordRestore(tx *gorm.DB, rec dto.DeletedRecord) error {
	switch rec.Kind {
	case "order":
		return record(tx, change{kind: "order", recordId: rec.RecordId, orderId: strPtr(rec.RecordId), action: "restored"})
	case "invoice":
		var orderId string
		if err := tx.Model(&dto.Invoice{}).Where("id = ?", rec.RecordId).Pluck("order_id", &orderId).Error; err != nil {
			return err
		}
		return record(tx, change{kind: "invoice", recordId: rec.RecordId, orderId: strPtr(orderId), action: "restored"})
	case "delivery":
		return record(tx, change{kind: "delivery", recordId: rec.RecordId, orderId: deliveryOrderPtr(tx, rec.RecordId), action: "restored"})
	case "delivery_item":
		var line dto.DeliveryItem
		if err := json.Unmarshal([]byte(rec.Payload), &line); err != nil {
			return err
		}
		return record(tx, change{kind: "delivery", recordId: line.DeliveryId, orderId: deliveryOrderPtr(tx, line.DeliveryId), action: "line_restored",
			subject: lineLabel(line.ItemName, line.Size), changes: valuesOf(line, true, "amount", "box_number")})
	case "delivery_photo":
		var photo dto.DeliveryPhoto
		if err := json.Unmarshal([]byte(rec.Payload), &photo); err != nil {
			return err
		}
		return record(tx, change{kind: "delivery", recordId: photo.DeliveryId, orderId: deliveryOrderPtr(tx, photo.DeliveryId), action: "photo_restored"})
	}
	return nil
}

// deliveryOrderPtr is the order a delivery is for, or nil (an SJ).
func deliveryOrderPtr(tx *gorm.DB, deliveryId string) *string {
	if id, err := deliveryOrder(tx, deliveryId); err == nil && id != "" {
		return &id
	}
	return nil
}

// insert creates rows exactly as they were (same ids), without touching the
// relation fields GORM would otherwise try to save alongside.
func insert[T any](tx *gorm.DB, rows []T) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.Omit(clause.Associations).Create(&rows).Error
}

func exists(tx *gorm.DB, model any, id any) (bool, error) {
	var n int64
	err := tx.Model(model).Where("id = ?", id).Count(&n).Error
	return n > 0, err
}

// unlinkMissing clears a restored row's client/contact link when that client
// or contact was deleted in the meantime; the row keeps its typed company
// name, like any other order or delivery whose client was removed.
func unlinkMissing(tx *gorm.DB, clientId, contactId **uint64) error {
	if *clientId != nil {
		ok, err := exists(tx, &dto.Client{}, **clientId)
		if err != nil {
			return err
		}
		if !ok {
			*clientId, *contactId = nil, nil
			return nil
		}
	}
	if *contactId != nil {
		ok, err := exists(tx, &dto.ClientContact{}, **contactId)
		if err != nil {
			return err
		}
		if !ok {
			*contactId = nil
		}
	}
	return nil
}

func restoreOrder(tx *gorm.DB, s orderSnapshot) error {
	if ok, err := exists(tx, &dto.Orders{}, s.Order.Id); err != nil || ok {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("An order %s was added since, so the deleted one can't be put back.", s.Order.Id)}
	}
	if err := unlinkMissing(tx, &s.Order.ClientId, &s.Order.ClientContactId); err != nil {
		return err
	}
	for i := range s.Deliveries {
		if err := unlinkMissing(tx, &s.Deliveries[i].ClientId, &s.Deliveries[i].ClientContactId); err != nil {
			return err
		}
	}
	if err := insert(tx, []dto.Orders{s.Order}); err != nil {
		return err
	}
	for _, step := range []func() error{
		func() error { return insert(tx, s.Items) },
		func() error { return insert(tx, s.Invoices) },
		func() error { return putSheets(tx, s.InvoiceSheets) },
		func() error { return insert(tx, s.Deliveries) },
		func() error { return insert(tx, s.DeliveryItems) },
		func() error { return insert(tx, s.DeliveryPhotos) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	// Relink only lines that are still unlinked; one linked elsewhere since keeps its new order.
	if len(s.ProductionLinks) > 0 {
		if err := tx.Model(&dto.ProductionItem{}).Where("id IN ? AND order_id IS NULL", s.ProductionLinks).Update("order_id", s.Order.Id).Error; err != nil {
			return err
		}
	}
	if len(s.OperationLinks) > 0 {
		if err := tx.Model(&dto.OperationItem{}).Where("id IN ? AND order_id IS NULL", s.OperationLinks).Update("order_id", s.Order.Id).Error; err != nil {
			return err
		}
	}
	if len(s.BuktiKasLinks) > 0 {
		if err := tx.Model(&dto.BuktiKasItem{}).Where("id IN ? AND order_id IS NULL", s.BuktiKasLinks).Update("order_id", s.Order.Id).Error; err != nil {
			return err
		}
	}
	if len(s.ReminderLinks) > 0 {
		if err := tx.Model(&dto.Reminder{}).Where("id IN ? AND order_id IS NULL", s.ReminderLinks).Update("order_id", s.Order.Id).Error; err != nil {
			return err
		}
	}
	// Its quotation too, unless that became another order meanwhile.
	if len(s.QuotationLinks) > 0 {
		if err := tx.Model(&dto.Quotation{}).Where("id IN ? AND order_id IS NULL", s.QuotationLinks).
			Updates(map[string]any{"order_id": s.Order.Id, "declined_at": nil}).Error; err != nil {
			return err
		}
	}
	return relinkPaid(tx, s.PaidBy)
}

func restoreInvoice(tx *gorm.DB, s invoiceSnapshot) error {
	if ok, err := exists(tx, &dto.Invoice{}, s.Invoice.Id); err != nil || ok {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("An invoice %s was added since, so the deleted one can't be put back.", s.Invoice.Id)}
	}
	if ok, err := exists(tx, &dto.Orders{}, s.Invoice.OrderId); err != nil || !ok {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("Order %s no longer exists; put it back first.", s.Invoice.OrderId)}
	}
	// The order may have been given another invoice of this type since.
	if err := refuseSecondInvoice(tx, s.Invoice.OrderId, s.Invoice.Type, s.Invoice.Id); err != nil {
		var be batchError
		if errors.As(err, &be) {
			return restoreConflict{be.msg}
		}
		return err
	}
	// It follows its order as it is now: cancelled since, an unpaid one is
	// cancelled with it; reactivated since, a cancelled one is unpaid again
	// (as UpdateOrders does to the order's invoices).
	cancelled, err := orderCancelled(tx, s.Invoice.OrderId)
	if err != nil {
		return err
	}
	switch {
	case cancelled && s.Invoice.Status == "unpaid":
		s.Invoice.Status = "cancelled"
	case !cancelled && s.Invoice.Status == "cancelled":
		s.Invoice.Status = "unpaid"
	}
	if err := insert(tx, []dto.Invoice{s.Invoice}); err != nil {
		return err
	}
	if s.Sheet != nil {
		if err := putSheets(tx, []savedSheet{*s.Sheet}); err != nil {
			return err
		}
	}
	if err := relinkPaid(tx, s.PaidBy); err != nil {
		return err
	}
	// Its figures were frozen when it was deleted; the order's items may
	// have changed since. An order with no items has no sum to follow.
	var items int64
	if err := tx.Model(&dto.Items{}).Where("order_id = ?", s.Invoice.OrderId).Count(&items).Error; err != nil {
		return err
	}
	if items == 0 {
		return nil
	}
	return syncOrderInvoices(tx, s.Invoice.OrderId)
}

func restoreDelivery(tx *gorm.DB, s deliverySnapshot) error {
	if ok, err := exists(tx, &dto.Delivery{}, s.Delivery.Id); err != nil || ok {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("A delivery %s was added since, so the deleted one can't be put back.", s.Delivery.Id)}
	}
	if s.Delivery.OrderId != nil {
		if ok, err := exists(tx, &dto.Orders{}, *s.Delivery.OrderId); err != nil || !ok {
			if err != nil {
				return err
			}
			return restoreConflict{fmt.Sprintf("Order %s no longer exists; put it back first.", *s.Delivery.OrderId)}
		}
	}
	if err := unlinkMissing(tx, &s.Delivery.ClientId, &s.Delivery.ClientContactId); err != nil {
		return err
	}
	if err := insert(tx, []dto.Delivery{s.Delivery}); err != nil {
		return err
	}
	// The order may have been delivered by other DOs since.
	before, err := shippedBefore(tx, s.Items)
	if err != nil {
		return err
	}
	if err := insert(tx, s.Items); err != nil {
		return err
	}
	if err := insert(tx, s.Photos); err != nil {
		return err
	}
	return refuseOverShipping(tx, before)
}

// restoreDeliveryItem puts one DO/SJ line back on its delivery.
func restoreDeliveryItem(tx *gorm.DB, line dto.DeliveryItem) error {
	if ok, err := exists(tx, &dto.Delivery{}, line.DeliveryId); err != nil || !ok {
		if err != nil {
			return err
		}
		return restoreConflict{fmt.Sprintf("Delivery %s no longer exists; put it back first.", line.DeliveryId)}
	}
	before, err := shippedBefore(tx, []dto.DeliveryItem{line})
	if err != nil {
		return err
	}
	if err := insert(tx, []dto.DeliveryItem{line}); err != nil {
		return err
	}
	return refuseOverShipping(tx, before)
}

func restoreClient(tx *gorm.DB, s clientSnapshot) error {
	if ok, err := exists(tx, &dto.Client{}, s.Client.Id); err != nil || ok {
		if err != nil {
			return err
		}
		return restoreConflict{"That client's record number is in use again, so it can't be put back."}
	}
	if err := insert(tx, []dto.Client{s.Client}); err != nil {
		return err
	}
	if err := insert(tx, s.Contacts); err != nil {
		return err
	}
	if err := insert(tx, s.Items); err != nil {
		return err
	}
	if err := insert(tx, s.Prices); err != nil {
		return err
	}
	// Orders and deliveries the delete unlinked, unless they've been linked to another client since.
	for _, rel := range []struct {
		model any
		links []clientLink
	}{{&dto.Orders{}, s.Orders}, {&dto.Delivery{}, s.Deliveries}} {
		for _, l := range rel.links {
			err := tx.Model(rel.model).Where("id = ? AND client_id IS NULL", l.Id).
				Updates(map[string]any{"client_id": s.Client.Id, "client_contact_id": l.ContactId}).Error
			if err != nil {
				return err
			}
		}
	}
	if len(s.Quotations) == 0 {
		return nil
	}
	return tx.Model(&dto.Quotation{}).Where("id IN ? AND client_id IS NULL", s.Quotations).Update("client_id", s.Client.Id).Error
}

func restoreSupplier(tx *gorm.DB, s supplierSnapshot) error {
	if ok, err := exists(tx, &dto.Supplier{}, s.Supplier.Id); err != nil || ok {
		if err != nil {
			return err
		}
		return restoreConflict{"That supplier's record number is in use again, so it can't be put back."}
	}
	if err := insert(tx, []dto.Supplier{s.Supplier}); err != nil {
		return err
	}
	if err := insert(tx, s.Materials); err != nil {
		return err
	}
	if err := insert(tx, s.Colors); err != nil {
		return err
	}
	if err := insert(tx, s.Documents); err != nil {
		return err
	}
	return insert(tx, s.Designs)
}

func restoreRecord(tx *gorm.DB, rec dto.DeletedRecord) error {
	unmarshal := func(v any) error { return json.Unmarshal([]byte(rec.Payload), v) }
	switch rec.Kind {
	case "order":
		var s orderSnapshot
		if err := unmarshal(&s); err != nil {
			return err
		}
		return restoreOrder(tx, s)
	case "invoice":
		var s invoiceSnapshot
		if err := unmarshal(&s); err != nil {
			return err
		}
		return restoreInvoice(tx, s)
	case "delivery":
		var s deliverySnapshot
		if err := unmarshal(&s); err != nil {
			return err
		}
		return restoreDelivery(tx, s)
	case "delivery_item":
		var line dto.DeliveryItem
		if err := unmarshal(&line); err != nil {
			return err
		}
		return restoreDeliveryItem(tx, line)
	case "delivery_photo":
		var photo dto.DeliveryPhoto
		if err := unmarshal(&photo); err != nil {
			return err
		}
		return restoreDeliveryPhoto(tx, photo)
	case "quotation":
		var q dto.Quotation
		if err := unmarshal(&q); err != nil {
			return err
		}
		return restoreQuotation(tx, q)
	case "reminder":
		var r dto.Reminder
		if err := unmarshal(&r); err != nil {
			return err
		}
		return restoreReminder(tx, r)
	case "client":
		var s clientSnapshot
		if err := unmarshal(&s); err != nil {
			return err
		}
		return restoreClient(tx, s)
	case "supplier":
		var s supplierSnapshot
		if err := unmarshal(&s); err != nil {
			return err
		}
		return restoreSupplier(tx, s)
	}
	return fmt.Errorf("unknown deleted record kind %q", rec.Kind)
}

// RestoreDeleted puts a deleted record back, with everything its delete
// removed, then forgets the snapshot so it can't be restored twice.
// POST /trash/:id/restore
func RestoreDeleted(c *gin.Context) {
	id := c.Param("id")
	db := connectAs(c)
	var rec dto.DeletedRecord
	// Read inside the transaction: two Undo clicks (or two people) at once
	// are taken one after the other, and the second finds nothing left to
	// put back instead of failing on the first one's rows.
	errNothing := errors.New("nothing to restore")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ?", id).First(&rec).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errNothing
			}
			return err
		}
		if err := restoreRecord(tx, rec); err != nil {
			return err
		}
		if err := recordRestore(tx, rec); err != nil {
			return err
		}
		return tx.Delete(&rec).Error
	})
	var conflict restoreConflict
	var refusedBy batchError
	switch {
	case errors.As(err, &refusedBy):
		c.JSON(refusedBy.status, gin.H{"error": refusedBy.msg})
	case errors.Is(err, errNothing):
		c.JSON(http.StatusNotFound, gin.H{"error": "There's nothing to put back: it was already restored, or deleted too long ago."})
	case errors.As(err, &conflict):
		c.JSON(http.StatusConflict, gin.H{"error": conflict.msg})
	case err != nil && strings.Contains(err.Error(), "UNIQUE"):
		c.JSON(http.StatusConflict, gin.H{"error": "Something with the same number was added since, so this can't be put back."})
	case err != nil:
		dbError(c, err)
	default:
		c.JSON(http.StatusOK, gin.H{"kind": rec.Kind, "record_id": rec.RecordId})
	}
}
