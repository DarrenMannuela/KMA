package handler

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"gorm.io/gorm"
)

// Rules that keep an order and its invoices agreeing, whichever screen made
// the change: its items (invoice totals follow them), its cancellation (a
// cancelled order takes no new items, deliveries or invoices), and Bukti Kas
// lines that pay one of its invoices.

// orderCancelled says whether the order exists and is cancelled. An empty
// id, or an order that isn't there, is not cancelled.
func orderCancelled(tx *gorm.DB, orderId string) (bool, error) {
	if orderId == "" {
		return false, nil
	}
	var o dto.Orders
	err := tx.Select("id", "cancelled_at").Where("id = ?", orderId).First(&o).Error
	if err == gorm.ErrRecordNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return o.CancelledAt != nil, nil
}

// cancelledOrderError is answered as 409 with its message shown as is.
type cancelledOrderError struct{ orderId string }

func (e cancelledOrderError) Error() string {
	return fmt.Sprintf("Order %s is cancelled. Reactivate it before changing it.", e.orderId)
}

// refuseIfCancelled returns a cancelledOrderError for a cancelled order.
func refuseIfCancelled(tx *gorm.DB, orderIds ...string) error {
	for _, id := range orderIds {
		cancelled, err := orderCancelled(tx, id)
		if err != nil {
			return err
		}
		if cancelled {
			return cancelledOrderError{id}
		}
	}
	return nil
}

// refuseSecondInvoice keeps an order to one DP invoice (a full invoice is a
// DP of 0) and one Pelunasan: the order page, the to-do list and the totals
// all read "the" DP of an order, and a second one was silently rewritten to
// match the first. Run it inside the transaction that writes the invoice.
func refuseSecondInvoice(tx *gorm.DB, orderId, typ, exceptId string) error {
	if orderId == "" || typ == "" {
		return nil
	}
	var other dto.Invoice
	err := tx.Select("id").Where("order_id = ? AND type = ? AND id <> ?", orderId, typ, exceptId).First(&other).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	name := "DP"
	if typ == "pelunasan" {
		name = "Pelunasan"
	}
	return batchError{http.StatusConflict, fmt.Sprintf("Order %s already has a %s invoice (%s). Open that one instead.", orderId, name, other.Id)}
}

// syncOrderInvoices brings an order's invoices in line with its items: the
// total is the items' sum; an unpaid DP keeps its percentage, a paid DP the
// amount it collected; a Pelunasan counts the DP's amount up to the total;
// the rest and what's owed follow, never below 0. The same sums the invoice
// page uses (utils/invoiceAmount.ts).
func syncOrderInvoices(tx *gorm.DB, orderId string) error {
	if orderId == "" {
		return nil
	}
	var total int64
	if err := tx.Model(&dto.Items{}).Where("order_id = ?", orderId).Select("COALESCE(SUM(sub_total), 0)").Scan(&total).Error; err != nil {
		return err
	}
	var own []dto.Invoice
	if err := tx.Where("order_id = ?", orderId).Find(&own).Error; err != nil {
		return err
	}
	var dpInv *dto.Invoice
	for i := range own {
		if own[i].Type == "dp" {
			dpInv = &own[i]
			break
		}
	}
	// dpAsked: what the DP invoice asks for (once paid, what it collected).
	// dpCounted: what a Pelunasan takes off the total for it.
	var dpAsked, dpCounted int64
	if dpInv != nil && dpInv.DownPayment != nil && *dpInv.DownPayment != 0 {
		dp := *dpInv.DownPayment
		switch {
		case dpInv.Status == "paid":
			// Money received stays as received, whatever the items do. It
			// used to be capped at the total and saved so: removing an
			// order's only item (to retype it, say) set a paid DP to 0 for
			// good, which made it a paid full invoice, and the Pelunasan
			// then asked for the whole amount again.
			dpAsked = dp
		case total == 0:
			// No items for now: nothing to take a percentage of, so the DP
			// keeps its amount until there are.
			dpAsked = dp
		case dpInv.Total == 0:
			dpAsked = min(dp, total)
		default:
			dpAsked = int64(math.Round(float64(total) * float64(dp) / float64(dpInv.Total)))
		}
		dpCounted = min(dpAsked, total)
	}
	for _, inv := range own {
		dp := int64(0)
		if inv.DownPayment != nil {
			dp = *inv.DownPayment
		}
		if inv.Type == "dp" {
			dp = dpAsked
		} else if dpInv != nil {
			dp = dpCounted
		}
		discount := int64(0)
		if inv.Discount != nil {
			discount = *inv.Discount
		}
		// Never below 0: a paid DP can be more than items that shrank after it.
		remaining := max(0, total-dp)
		ar := max(0, remaining-discount)
		oldDp := int64(0)
		if inv.DownPayment != nil {
			oldDp = *inv.DownPayment
		}
		if inv.Total == total && oldDp == dp && inv.Remaining == remaining && inv.ArReceivable == ar {
			continue
		}
		if err := tx.Model(&dto.Invoice{}).Where("id = ?", inv.Id).Updates(map[string]interface{}{
			"total": total, "down_payment": dp, "remaining": remaining, "ar_receivable": ar,
		}).Error; err != nil {
			return err
		}
		// The invoice's history shows its sums following the items (the
		// change to the items is in the order's).
		after := inv
		after.Total, after.DownPayment = total, &dp
		cols := []string{"total"}
		if oldDp != dp {
			cols = append(cols, "down_payment")
		}
		if err := record(tx, change{kind: "invoice", recordId: inv.Id, orderId: strPtr(inv.OrderId), action: "recalculated",
			changes: changedFields(inv, after, cols...)}); err != nil {
			return err
		}
	}
	return reconcileOrderPayments(tx, orderId)
}

// ── Bukti Kas lines that pay an invoice ──
//
// A Bukti Kas line with invoice_id is that invoice's payment: the invoice is
// paid, dated the Bukti Kas's date (the earliest, if several lines share it).
// Only an unpaid invoice can be linked, so an invoice with linked lines was
// paid by them; when the last link goes (line deleted or unlinked) it is
// unpaid again.

// buktiKasDate reads a Bukti Kas date ("2026-10-17", or a full timestamp
// from older rows) as the moment to store as paid_date.
func buktiKasDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// checkInvoiceLink validates linking a line to an invoice: it exists, isn't
// cancelled, belongs to the line's order (when it has one), and is unpaid
// unless other lines already pay it (a payment in parts). It returns the
// invoice's order, which the line then takes.
// kept: the line paid this invoice before the edit too. Its other fields
// (amount, description) can change then, though the invoice reads paid —
// paid by this very line.
func checkInvoiceLink(tx *gorm.DB, invoiceId string, lineOrder *string, lineId uint, kept bool) (string, error) {
	var inv dto.Invoice
	if err := tx.Where("id = ?", invoiceId).First(&inv).Error; err != nil {
		return "", batchError{http.StatusBadRequest, fmt.Sprintf("Invoice %s doesn't exist", invoiceId)}
	}
	if inv.Status == "cancelled" {
		return "", batchError{http.StatusConflict, fmt.Sprintf("Invoice %s is cancelled with its order", invoiceId)}
	}
	if lineOrder != nil && *lineOrder != "" && *lineOrder != inv.OrderId {
		return "", batchError{http.StatusBadRequest, fmt.Sprintf("Invoice %s belongs to order %s, not %s", invoiceId, inv.OrderId, *lineOrder)}
	}
	if inv.Status == "paid" && !kept {
		var others struct {
			N   int64
			Sum int64
		}
		if err := tx.Model(&dto.BuktiKasItem{}).Where("invoice_id = ? AND id <> ?", invoiceId, lineId).
			Select("COUNT(*) AS n, COALESCE(SUM(price), 0) AS sum").Scan(&others).Error; err != nil {
			return "", err
		}
		if others.N == 0 {
			return "", batchError{http.StatusConflict, fmt.Sprintf("Invoice %s is already marked paid", invoiceId)}
		}
		// A payment in parts adds lines until the amount is covered, not
		// past it: two people each recording the full payment at once
		// would otherwise both get in.
		if others.Sum >= invoiceDue(inv) {
			return "", batchError{http.StatusConflict, fmt.Sprintf("Invoice %s is already fully paid by its Bukti Kas lines", invoiceId)}
		}
	}
	return inv.OrderId, nil
}

// invoiceDue is what an invoice asks for: a DP invoice its down payment,
// any other what's left after it, less the discount (as the app's
// invoiceAmount, from the stored figures syncOrderInvoices keeps current).
func invoiceDue(inv dto.Invoice) int64 {
	if inv.Type == "dp" && inv.DownPayment != nil && *inv.DownPayment > 0 {
		return *inv.DownPayment
	}
	if inv.ArReceivable == 0 {
		// Saved before ar_receivable was kept: 0 there, whatever is left.
		discount := int64(0)
		if inv.Discount != nil {
			discount = *inv.Discount
		}
		return max(0, inv.Remaining-discount)
	}
	return inv.ArReceivable
}

// reconcileInvoicePayments sets each listed invoice paid or unpaid from the
// Bukti Kas lines that link it now.
func reconcileInvoicePayments(tx *gorm.DB, invoiceIds map[string]bool) error {
	ids := make([]string, 0, len(invoiceIds))
	for id := range invoiceIds {
		if id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		var inv dto.Invoice
		if err := tx.Where("id = ?", id).First(&inv).Error; err != nil {
			continue // deleted since: nothing to set
		}
		// A cancelled invoice follows its order, not its lines: an
		// instalment already in, then a discount, then any change to that
		// Bukti Kas set one paid on a cancelled order. Reactivating the
		// order re-checks it (UpdateOrders).
		if inv.Status == "cancelled" {
			continue
		}
		var lines []struct {
			Date  string
			Price int64
		}
		if err := tx.Table("bukti_kas_items AS i").Joins("JOIN bukti_kas_headers AS h ON h.id = i.header_id").
			Where("i.invoice_id = ?", id).Select("h.date AS date, i.price AS price").Scan(&lines).Error; err != nil {
			return err
		}
		// Paid once its lines add up to what it asks for: an instalment
		// leaves it unpaid (it marked the whole invoice paid, and the rest
		// could then never be recorded), and the line that completes it
		// dates the payment.
		var sum int64
		var paid *time.Time
		for _, l := range lines {
			sum += l.Price
			if t, ok := buktiKasDate(l.Date); ok && (paid == nil || t.After(*paid)) {
				tt := t
				paid = &tt
			}
		}
		if len(lines) == 0 || sum < invoiceDue(inv) {
			if inv.Status == "paid" {
				if err := tx.Model(&dto.Invoice{}).Where("id = ?", id).Updates(map[string]interface{}{"status": "unpaid", "paid_date": nil}).Error; err != nil {
					return err
				}
				after := inv
				after.Status, after.PaidDate = "unpaid", nil
				if err := recordPayment(tx, inv, after); err != nil {
					return err
				}
			}
			continue
		}
		if inv.Status == "paid" && inv.PaidDate != nil && paid != nil && inv.PaidDate.Equal(*paid) {
			continue // as it was: nothing to write or to add to its history
		}
		if err := tx.Model(&dto.Invoice{}).Where("id = ?", id).Updates(map[string]interface{}{"status": "paid", "paid_date": paid}).Error; err != nil {
			return err
		}
		after := inv
		after.Status, after.PaidDate = "paid", paid
		if err := recordPayment(tx, inv, after); err != nil {
			return err
		}
	}
	return nil
}

// reconcileOrderPayments re-checks the order's invoices that Bukti Kas lines
// pay, after their amounts may have changed (items changed, a DP's
// percentage or a discount edited): one whose lines no longer reach its new
// amount is unpaid again, and one they now cover is paid. It stayed paid at
// Rp 612.000 with Rp 510.000 of lines, and the gap counted as cash in.
// Invoices without lines (paid by hand, or not at all) aren't touched.
func reconcileOrderPayments(tx *gorm.DB, orderId string) error {
	if orderId == "" {
		return nil
	}
	var ids []string
	if err := tx.Table("bukti_kas_items AS i").Joins("JOIN invoices AS v ON v.id = i.invoice_id").
		Where("v.order_id = ? AND v.status <> ?", orderId, "cancelled").Distinct().Pluck("i.invoice_id", &ids).Error; err != nil {
		return err
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return reconcileInvoicePayments(tx, set)
}

// recordPayment writes an invoice paid (or unpaid again) through a Bukti
// Kas line to the invoice's history.
func recordPayment(tx *gorm.DB, before, after dto.Invoice) error {
	return record(tx, change{kind: "invoice", recordId: before.Id, orderId: strPtr(before.OrderId), action: "updated",
		changes: changedFields(before, after, "status", "paid_date")})
}

// linkedInvoices lists the invoices paid by the given lines.
func linkedInvoices(lines []dto.BuktiKasItem, into map[string]bool) {
	for _, l := range lines {
		if l.InvoiceId != nil && *l.InvoiceId != "" {
			into[*l.InvoiceId] = true
		}
	}
}
