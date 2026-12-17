package handler

import (
	"encoding/json"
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
	db := Connect()
	if err := c.ShouldBindBodyWithJSON(&newInvoice); err != nil {
		bindError(c, err)
		return
	}

	if refuseDocID(c, &newInvoice.Id) {
		return
	}
	if msg := invoiceMoneyError(newInvoice.DownPayment, newInvoice.Discount); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	// As PostOrders: a precheck for the common "same suggested number" case;
	// a create failure after it is treated as the simultaneous case.
	var conflict dto.Invoice
	if err := db.Where("id = ?", newInvoice.Id).First(&conflict).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "An invoice with this ID already exists"})
		return
	}

	// A cancelled order isn't billed; reactivate it first.
	var order dto.Orders
	if err := db.Where("id = ?", newInvoice.OrderId).First(&order).Error; err == nil && order.CancelledAt != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "This order is cancelled. Reactivate it before making an invoice."})
		return
	}

	result := db.Create(&newInvoice)
	if result.Error != nil {
		// Two requests can both pass the precheck; the primary key then lets
		// only one in.
		createError(c, result.Error, "An invoice with this ID already exists")
		return
	}
	c.JSON(201, newInvoice)
}

func UpdateInvoice(c *gin.Context) {
	id := getID(c)
	var existing dto.Invoice
	db := Connect()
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
	if newId != existing.Id {
		var conflict dto.Invoice
		if err := db.Where("id = ?", newId).First(&conflict).Error; err == nil {
			c.JSON(http.StatusConflict, gin.H{"error": "An invoice with this ID already exists"})
			return
		}
	}

	updates := map[string]interface{}{"id": newId}
	if _, ok := raw["order_id"]; ok {
		updates["order_id"] = body.OrderId
	}
	if _, ok := raw["type"]; ok {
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
	if _, ok := raw["status"]; ok {
		// Paid by a Bukti Kas line: it's unpaid again only by unlinking that
		// line, so the two can't disagree.
		if body.Status != "paid" && existing.Status == "paid" {
			var linked int64
			db.Model(&dto.BuktiKasItem{}).Where("invoice_id = ?", existing.Id).Count(&linked)
			if linked > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "This invoice is paid by a Bukti Kas line. Unlink or delete that line to make it unpaid."})
				return
			}
		}
		updates["status"] = body.Status
	}

	// One transaction, so a renamed invoice never loses its print-page
	// formatting: the sheet moves to the new number with it.
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&dto.Invoice{}).Where("id = ?", existing.Id).Updates(updates).Error; err != nil {
			return err
		}
		if newId == existing.Id {
			return nil
		}
		// A sheet left under the new number (its invoice long gone) gives way.
		if err := tx.Where("invoice_id = ?", newId).Delete(&dto.InvoiceSheet{}).Error; err != nil {
			return err
		}
		if err := tx.Model(&dto.InvoiceSheet{}).Where("invoice_id = ?", existing.Id).Update("invoice_id", newId).Error; err != nil {
			return err
		}
		// Bukti Kas lines paying it point at the new number too.
		return tx.Model(&dto.BuktiKasItem{}).Where("invoice_id = ?", existing.Id).Update("invoice_id", newId).Error
	}); err != nil {
		dbError(c, err)
		return
	}

	var updated dto.Invoice
	if err := db.Where("id = ?", newId).First(&updated).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update saved but the record could not be reloaded"})
		return
	}
	c.JSON(http.StatusOK, updated)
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
