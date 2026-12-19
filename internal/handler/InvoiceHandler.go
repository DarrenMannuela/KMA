package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func GetInvoice(c *gin.Context) {
	var invoices []dto.Invoice
	db := Connect()
	result := db.Find(&invoices)
	if result.Error != nil {
		dbError(c, result.Error)
		return
	}
	c.JSON(200, invoices)
}

func GetInvoiceByID(c *gin.Context) {
	id := getID(c)
	var invoice dto.Invoice
	db := Connect()
	if err := db.Where("id = ?", id).First(&invoice).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}
	c.JSON(200, invoice)
}

func PostInvoice(c *gin.Context) {
	var newInvoice dto.Invoice
	db := connectAs(c)
	if err := c.ShouldBindBodyWithJSON(&newInvoice); err != nil {
		bindError(c, err)
		return
	}

	if refuseDocID(c, &newInvoice.Id) {
		return
	}
	if msg := firstError(invoiceTypeError(newInvoice.Type), invoiceMoneyError(newInvoice.DownPayment, newInvoice.Discount)); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	// The checks run inside the transaction, which holds SQLite's write
	// lock from its start: two people saving at the same moment are taken
	// one after the other, so the second sees the first one's invoice (a
	// DP made twice from two screens) or a cancellation made meanwhile.
	err := db.Transaction(func(tx *gorm.DB) error {
		if taken, err := exists(tx, &dto.Invoice{}, newInvoice.Id); err != nil || taken {
			if err != nil {
				return err
			}
			return batchError{http.StatusConflict, invoiceExistsMsg}
		}
		// A cancelled order isn't billed; reactivate it first.
		cancelled, err := orderCancelled(tx, newInvoice.OrderId)
		if err != nil {
			return err
		}
		if cancelled {
			return batchError{http.StatusConflict, "This order is cancelled. Reactivate it before making an invoice."}
		}
		if err := refuseSecondInvoice(tx, newInvoice.OrderId, newInvoice.Type, newInvoice.Id); err != nil {
			return err
		}
		if err := tx.Create(&newInvoice).Error; err != nil {
			return err
		}
		if err := record(tx, change{kind: "invoice", recordId: newInvoice.Id, orderId: strPtr(newInvoice.OrderId), action: "created"}); err != nil {
			return err
		}
		// The form's total came from the items as they were when it opened;
		// someone may have changed them since. Like every item change, the
		// new invoice follows the order's items as they are now (an order
		// with no items has no sum to follow).
		var items int64
		if err := tx.Model(&dto.Items{}).Where("order_id = ?", newInvoice.OrderId).Count(&items).Error; err != nil {
			return err
		}
		if items == 0 {
			return nil
		}
		if err := syncOrderInvoices(tx, newInvoice.OrderId); err != nil {
			return err
		}
		return tx.Where("id = ?", newInvoice.Id).First(&newInvoice).Error
	})
	if err != nil {
		if isUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": invoiceExistsMsg})
			return
		}
		answerTxError(c, err)
		return
	}
	c.JSON(201, newInvoice)
}

const invoiceExistsMsg = "An invoice with this ID already exists"

func UpdateInvoice(c *gin.Context) {
	id := getID(c)
	var existing dto.Invoice
	db := connectAs(c)
	if err := db.Where("id = ?", id).First(&existing).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}

	// raw tells us which fields the client actually sent — a PATCH with
	// only {"status": "paid"} must leave everything else (total, dates,
	// client details, etc.) untouched.
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	var body dto.Invoice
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
	if msg := invoiceMoneyError(body.DownPayment, body.Discount); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	_, typeSent := raw["type"]
	if typeSent {
		if msg := invoiceTypeError(body.Type); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
	}

	updates := map[string]interface{}{"id": newId}
	_, orderSent := raw["order_id"]
	if orderSent {
		updates["order_id"] = body.OrderId
	}
	if typeSent {
		updates["type"] = body.Type
	}
	if _, ok := raw["kepada_yth"]; ok {
		updates["kepada_yth"] = body.KepadaYth
	}
	if _, ok := raw["untuk"]; ok {
		updates["untuk"] = body.Untuk
	}
	if _, ok := raw["alamat"]; ok {
		updates["alamat"] = body.Alamat
	}
	if _, ok := raw["email"]; ok {
		updates["email"] = body.Email
	}
	if _, ok := raw["telp"]; ok {
		updates["telp"] = body.Telp
	}
	if _, ok := raw["start_produksi"]; ok {
		updates["start_produksi"] = body.StartProduksi
	}
	if _, ok := raw["lama_produksi"]; ok {
		updates["lama_produksi"] = body.LamaProduksi
	}
	if _, ok := raw["total"]; ok {
		updates["total"] = body.Total
	}
	if _, ok := raw["down_payment"]; ok {
		updates["down_payment"] = body.DownPayment
	}
	if _, ok := raw["discount"]; ok {
		updates["discount"] = body.Discount
	}
	if _, ok := raw["remaining"]; ok {
		updates["remaining"] = body.Remaining
	}
	if _, ok := raw["ar_receivable"]; ok {
		updates["ar_receivable"] = body.ArReceivable
	}
	if _, ok := raw["tanggal"]; ok {
		updates["tanggal"] = body.Tanggal
	}
	if _, ok := raw["due_date"]; ok {
		updates["due_date"] = body.DueDate
	}
	if _, ok := raw["paid_date"]; ok {
		updates["paid_date"] = body.PaidDate
	}
	_, statusSent := raw["status"]
	if statusSent {
		updates["status"] = body.Status
	}

	// One transaction, so a renamed invoice never loses its print-page
	// formatting: the sheet moves to the new number with it. The checks
	// are inside it too (it holds the write lock from its start), so they
	// see what is there now, not what was there before someone else's
	// save landed.
	err := db.Transaction(func(tx *gorm.DB) error {
		var cur dto.Invoice
		if err := tx.Where("id = ?", existing.Id).First(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errChangedElsewhere
			}
			return err
		}
		if newId != cur.Id {
			if taken, err := exists(tx, &dto.Invoice{}, newId); err != nil || taken {
				if err != nil {
					return err
				}
				return batchError{http.StatusConflict, invoiceExistsMsg}
			}
		}
		orderId, typ := cur.OrderId, cur.Type
		if orderSent {
			orderId = body.OrderId
		}
		if typeSent {
			typ = body.Type
		}
		if orderId != cur.OrderId || typ != cur.Type {
			if err := refuseSecondInvoice(tx, orderId, typ, cur.Id); err != nil {
				return err
			}
		}
		if orderId != cur.OrderId {
			cancelled, err := orderCancelled(tx, orderId)
			if err != nil {
				return err
			}
			if cancelled {
				return batchError{http.StatusConflict, "This order is cancelled. Reactivate it before making an invoice."}
			}
		}
		if statusSent && body.Status != cur.Status {
			// A cancelled order's invoices follow it; reactivating the
			// order is what makes them payable again.
			if err := refuseIfCancelled(tx, orderId); err != nil {
				return err
			}
			// Paid by a Bukti Kas line: it's unpaid again only by
			// unlinking that line, so the two can't disagree.
			if body.Status != "paid" && cur.Status == "paid" {
				var linked int64
				if err := tx.Model(&dto.BuktiKasItem{}).Where("invoice_id = ?", cur.Id).Count(&linked).Error; err != nil {
					return err
				}
				if linked > 0 {
					return batchError{http.StatusConflict, "This invoice is paid by a Bukti Kas line. Unlink or delete that line to make it unpaid."}
				}
			}
		}

		res := tx.Model(&dto.Invoice{}).Where("id = ?", cur.Id).Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errChangedElsewhere
		}
		if err := recordInvoiceEdit(tx, cur, newId, updates); err != nil {
			return err
		}
		if newId == cur.Id {
			return nil
		}
		// A sheet left under the new number (its invoice long gone) gives way.
		if err := tx.Where("invoice_id = ?", newId).Delete(&dto.InvoiceSheet{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&dto.InvoiceSheet{}).Where("invoice_id = ?", cur.Id).Update("invoice_id", newId).Error; err != nil {
			return err
		}
		// Bukti Kas lines paying it point at the new number too.
		return tx.Model(&dto.BuktiKasItem{}).Where("invoice_id = ?", cur.Id).Update("invoice_id", newId).Error
	})
	if err != nil {
		if isUniqueViolation(err) {
			c.JSON(http.StatusConflict, gin.H{"error": invoiceExistsMsg})
			return
		}
		answerTxError(c, err)
		return
	}

	var updated dto.Invoice
	if err := db.Where("id = ?", newId).First(&updated).Error; err != nil {
		// Saved, then renamed or deleted by someone else before it could be
		// read back.
		c.JSON(http.StatusConflict, gin.H{"error": changedElsewhereMsg})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// recordInvoiceEdit writes an invoice edit to its history: a new number,
// then the fields that changed.
func recordInvoiceEdit(tx *gorm.DB, before dto.Invoice, newId string, updates map[string]interface{}) error {
	var after dto.Invoice
	if err := tx.Where("id = ?", newId).First(&after).Error; err != nil {
		return err
	}
	if newId != before.Id {
		if err := moveHistory(tx, "invoice", before.Id, newId); err != nil {
			return err
		}
		if err := record(tx, renamed("invoice", before.Id, newId, strPtr(after.OrderId))); err != nil {
			return err
		}
	}
	cols := make([]string, 0, len(updates))
	for col := range updates {
		if col != "id" {
			cols = append(cols, col)
		}
	}
	return record(tx, change{kind: "invoice", recordId: newId, orderId: strPtr(after.OrderId), action: "updated",
		changes: changedFields(before, after, cols...)})
}

func DeleteInvoice(c *gin.Context) {
	id := getID(c)
	deleteWithTrash(c, "invoice", id, "Invoice not found", func(tx *gorm.DB) (any, error) {
		snap, err := snapshotInvoice(tx, id)
		if err != nil {
			return nil, err
		}
		if err := tx.Where("id = ?", id).Delete(&dto.Invoice{}).Error; err != nil {
			return nil, err
		}
		// Bukti Kas lines that paid it stay (the cash came in) but no longer
		// point at it.
		if err := tx.Model(&dto.BuktiKasItem{}).Where("invoice_id = ?", id).Update("invoice_id", nil).Error; err != nil {
			return nil, err
		}
		// Its formatting goes too (kept in the snapshot for Undo).
		return snap, tx.Where("invoice_id = ?", id).Delete(&dto.InvoiceSheet{}).Error
	})
}
