package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
)

// The money rules an order's invoices follow when its items change
// (syncOrderInvoices), one at a time.

// What a paid DP collected is money received: an item change never lowers
// it for good. Deleting the order's only item and adding it back (fixing a
// typo, say) used to cap the paid DP at the empty order's total of 0, and
// it stayed 0, which made it a paid full invoice.
func TestAPaidDPKeepsWhatItCollected(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 3, 5, 0, 0, 0, 0, time.UTC)
	dp, zero := int64(500), int64(0)
	seed(t, &dto.Orders{Id: "M71/KMA/93", Date: date})
	seed(t, &dto.Items{OrderId: "M71/KMA/93", ItemName: "KAOS", Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Invoice{Id: "M71/DP/93", OrderId: "M71/KMA/93", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "paid"})
	seed(t, &dto.Invoice{Id: "M71/PL/93", OrderId: "M71/KMA/93", Type: "pelunasan", Total: 1000, DownPayment: &dp, Discount: &zero, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})

	// More items: the paid DP stays 500 (not 50% of the new total); the Pelunasan owes the rest.
	if w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "M71/KMA/93", "item_name": "TOPI", "amount": 10, "price": 100, "sub_total": 1000}`); w.Code != http.StatusCreated {
		t.Fatalf("add item: %d %s", w.Code, w.Body.String())
	}
	if d, p := invoiceRow(t, "M71/DP/93"), invoiceRow(t, "M71/PL/93"); *d.DownPayment != 500 || p.Total != 2000 || *p.DownPayment != 500 || p.ArReceivable != 1500 {
		t.Fatalf("after adding: DP %d, Pelunasan %d/%d/%d; want 500, 2000/500/1500", *d.DownPayment, p.Total, *p.DownPayment, p.ArReceivable)
	}

	// Every item removed, then the order's items put back.
	var items []dto.Items
	Connect().Where("order_id = ?", "M71/KMA/93").Find(&items)
	for _, it := range items {
		if w := callOn(t, r, http.MethodDelete, "/item/"+itoa(uint(it.Id)), ""); w.Code != http.StatusNoContent {
			t.Fatalf("delete item: %d %s", w.Code, w.Body.String())
		}
	}
	// Nothing left to pay on an empty order.
	if p := invoiceRow(t, "M71/PL/93"); p.Total != 0 || p.ArReceivable != 0 {
		t.Fatalf("empty order: Pelunasan %d/%d, want 0/0", p.Total, p.ArReceivable)
	}
	if w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "M71/KMA/93", "item_name": "KAOS", "amount": 10, "price": 100, "sub_total": 1000}`); w.Code != http.StatusCreated {
		t.Fatalf("add back: %d %s", w.Code, w.Body.String())
	}
	d, p := invoiceRow(t, "M71/DP/93"), invoiceRow(t, "M71/PL/93")
	if *d.DownPayment != 500 {
		t.Errorf("paid DP after the items came back: %d, want the 500 it collected", *d.DownPayment)
	}
	if p.Total != 1000 || *p.DownPayment != 500 || p.Remaining != 500 || p.ArReceivable != 500 {
		t.Errorf("Pelunasan after the items came back: %d/%d/%d/%d, want 1000/500/500/500", p.Total, *p.DownPayment, p.Remaining, p.ArReceivable)
	}
}

// Items that end up below what a paid DP collected: the Pelunasan counts
// only up to the total and owes nothing (never a negative amount).
func TestItemsBelowAPaidDPOweNothing(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 3, 6, 0, 0, 0, 0, time.UTC)
	dp, zero := int64(500), int64(0)
	seed(t, &dto.Orders{Id: "M72/KMA/93", Date: date})
	seed(t, &dto.Items{OrderId: "M72/KMA/93", ItemName: "KAOS", Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Invoice{Id: "M72/DP/93", OrderId: "M72/KMA/93", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "paid"})
	seed(t, &dto.Invoice{Id: "M72/PL/93", OrderId: "M72/KMA/93", Type: "pelunasan", Total: 1000, DownPayment: &dp, Discount: &zero, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})
	var it dto.Items
	Connect().Where("order_id = ?", "M72/KMA/93").First(&it)
	if w := callOn(t, r, http.MethodPatch, "/item/"+itoa(uint(it.Id)), `{"amount": 3, "sub_total": 300}`); w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body.String())
	}
	p := invoiceRow(t, "M72/PL/93")
	if p.Total != 300 || *p.DownPayment != 300 || p.Remaining != 0 || p.ArReceivable != 0 {
		t.Errorf("Pelunasan: %d/%d/%d/%d, want 300/300/0/0", p.Total, *p.DownPayment, p.Remaining, p.ArReceivable)
	}
}

// An unpaid DP keeps its percentage, rounded to the rupiah; a discount
// bigger than what's left floors what's owed at 0 and is kept as typed.
func TestUnpaidDPRoundsAndDiscountFloorsAtZero(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 3, 7, 0, 0, 0, 0, time.UTC)
	dp, discount := int64(500), int64(900)
	seed(t, &dto.Orders{Id: "M73/KMA/93", Date: date})
	seed(t, &dto.Items{OrderId: "M73/KMA/93", ItemName: "KAOS", Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Invoice{Id: "M73/DP/93", OrderId: "M73/KMA/93", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})
	seed(t, &dto.Invoice{Id: "M73/PL/93", OrderId: "M73/KMA/93", Type: "pelunasan", Total: 1000, DownPayment: &dp, Discount: &discount, Remaining: 500, ArReceivable: 0, Tanggal: date, Status: "unpaid"})
	// 1001 at 50% is 500.5: rounds to 501.
	if w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "M73/KMA/93", "item_name": "STIKER", "amount": 1, "price": 1, "sub_total": 1}`); w.Code != http.StatusCreated {
		t.Fatalf("add item: %d %s", w.Code, w.Body.String())
	}
	d, p := invoiceRow(t, "M73/DP/93"), invoiceRow(t, "M73/PL/93")
	if d.Total != 1001 || *d.DownPayment != 501 {
		t.Errorf("DP: %d/%d, want 1001/501", d.Total, *d.DownPayment)
	}
	if *p.DownPayment != 501 || p.Remaining != 500 || p.ArReceivable != 0 || p.Discount == nil || *p.Discount != 900 {
		t.Errorf("Pelunasan: DP %d, remaining %d, owed %d, discount %v; want 501, 500, 0, 900", *p.DownPayment, p.Remaining, p.ArReceivable, p.Discount)
	}
}

// A full invoice (a DP invoice at 0%) collects the whole order: it follows
// the items, minus its discount.
func TestAFullInvoiceFollowsTheItems(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 3, 8, 0, 0, 0, 0, time.UTC)
	zero, discount := int64(0), int64(100)
	seed(t, &dto.Orders{Id: "M74/KMA/93", Date: date})
	seed(t, &dto.Items{OrderId: "M74/KMA/93", ItemName: "KAOS", Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Invoice{Id: "M74/INV/93", OrderId: "M74/KMA/93", Type: "dp", Total: 1000, DownPayment: &zero, Discount: &discount, Remaining: 1000, ArReceivable: 900, Tanggal: date, Status: "unpaid"})
	if w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "M74/KMA/93", "item_name": "TOPI", "amount": 5, "price": 100, "sub_total": 500}`); w.Code != http.StatusCreated {
		t.Fatalf("add item: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "M74/INV/93"); inv.Total != 1500 || *inv.DownPayment != 0 || inv.Remaining != 1500 || inv.ArReceivable != 1400 {
		t.Errorf("full invoice: %d/%d/%d/%d, want 1500/0/1500/1400", inv.Total, *inv.DownPayment, inv.Remaining, inv.ArReceivable)
	}
}

// A cancelled invoice follows its order, not its Bukti Kas lines. An
// instalment came in, the order was cancelled, a discount brought the
// invoice below the instalment, and then any change to that Bukti Kas
// marked the invoice paid on a cancelled order. It stays cancelled now,
// and reactivating the order is what makes it paid.
func TestACancelledInvoiceStaysCancelledUntilReactivated(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 7, 1, 0, 0, 0, 0, time.UTC)
	zero := int64(0)
	inv := "M75/INV/93"
	seed(t, &dto.Orders{Id: "M75/KMA/93", Date: date, CancelledAt: &date})
	seed(t, &dto.Items{OrderId: "M75/KMA/93", ItemName: "KAOS", Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Invoice{Id: inv, OrderId: "M75/KMA/93", Type: "dp", Total: 1000, DownPayment: &zero, Discount: &zero, Remaining: 1000, ArReceivable: 1000, Tanggal: date, Status: "cancelled"})
	seed(t, &dto.BuktiKasHeader{Id: "M75/BK/93", Date: "2093-07-01"})
	seed(t, &dto.BuktiKasItem{HeaderId: "M75/BK/93", Description: "instalment", Price: 600, InvoiceId: &inv})

	if w := callOn(t, r, http.MethodPatch, "/invoice/"+inv, `{"discount": 500}`); w.Code != http.StatusOK {
		t.Fatalf("discount: %d %s", w.Code, w.Body.String())
	}
	if w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"header_update": [{"id": "M75/BK/93", "date": "2093-07-02"}]}`); w.Code != http.StatusOK {
		t.Fatalf("new date: %d %s", w.Code, w.Body.String())
	}
	if got := invoiceRow(t, inv); got.Status != "cancelled" || got.PaidDate != nil {
		t.Fatalf("cancelled invoice after its Bukti Kas changed: %s, paid %v", got.Status, got.PaidDate)
	}

	if w := callOn(t, r, http.MethodPatch, "/order/M75/KMA/93", `{"cancelled_at": null}`); w.Code != http.StatusOK {
		t.Fatalf("reactivate: %d %s", w.Code, w.Body.String())
	}
	got := invoiceRow(t, inv)
	if got.Status != "paid" || got.PaidDate == nil || !got.PaidDate.Equal(time.Date(2093, 7, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("reactivated, its 600 of lines cover the 500 it asks: %s, paid %v", got.Status, got.PaidDate)
	}
}

// An invoice moved to another order takes the Bukti Kas lines paying it
// along: a line's order is its invoice's (checkInvoiceLink), so the cash
// counts for the order it now pays.
func TestAnInvoiceMovedToAnotherOrderTakesItsBuktiKasLines(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 8, 1, 0, 0, 0, 0, time.UTC)
	zero := int64(0)
	inv, from, to := "M76/INV/93", "M76/KMA/93", "M77/KMA/93"
	seed(t, &dto.Orders{Id: from, Date: date}, &dto.Orders{Id: to, Date: date})
	seed(t, &dto.Invoice{Id: inv, OrderId: from, Type: "dp", Total: 1000, DownPayment: &zero, Discount: &zero, Remaining: 1000, ArReceivable: 1000, Tanggal: date, Status: "paid", PaidDate: &date})
	seed(t, &dto.BuktiKasHeader{Id: "M76/BK/93", Date: "2093-08-01"})
	seed(t, &dto.BuktiKasItem{HeaderId: "M76/BK/93", Description: "paid", Price: 1000, OrderId: &from, InvoiceId: &inv})

	if w := callOn(t, r, http.MethodPatch, "/invoice/"+inv, `{"order_id": "`+to+`"}`); w.Code != http.StatusOK {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	var line dto.BuktiKasItem
	Connect().Where("invoice_id = ?", inv).First(&line)
	if line.OrderId == nil || *line.OrderId != to {
		t.Fatalf("line paying the moved invoice is on order %s, want %s", orderRef(line.OrderId), to)
	}
	if got := invoiceRow(t, inv); got.Status != "paid" {
		t.Errorf("moved invoice: %s", got.Status)
	}
}

// An invoice is unpaid or paid; "cancelled" comes only with its order. A
// new one with no status is unpaid.
func TestInvoiceStatusIsUnpaidOrPaid(t *testing.T) {
	r := concurrencyRouter()
	date := time.Date(2093, 9, 1, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "M78/KMA/93", Date: date})
	body := func(id, typ, status string) string {
		return `{"id": "` + id + `", "order_id": "M78/KMA/93", "type": "` + typ + `", "kepada_yth": "X", "untuk": "X", "alamat": "X", "tanggal": "2093-09-01T00:00:00Z"` + status + `}`
	}
	for _, s := range []string{`, "status": "lunas"`, `, "status": "cancelled"`} {
		if w := callOn(t, r, http.MethodPost, "/invoice", body("M78/X/93", "dp", s)); w.Code != http.StatusBadRequest {
			t.Errorf("new invoice%s: %d %s", s, w.Code, w.Body.String())
		}
	}
	if w := callOn(t, r, http.MethodPost, "/invoice", body("M78/DP/93", "dp", "")); w.Code != http.StatusCreated {
		t.Fatalf("new invoice, no status: %d %s", w.Code, w.Body.String())
	}
	if got := invoiceRow(t, "M78/DP/93"); got.Status != "unpaid" {
		t.Errorf("new invoice with no status: %q, want unpaid", got.Status)
	}
	for _, s := range []string{`"PAID"`, `""`, `"cancelled"`} {
		if w := callOn(t, r, http.MethodPatch, "/invoice/M78/DP/93", `{"status": `+s+`}`); w.Code != http.StatusBadRequest {
			t.Errorf("status %s: %d %s", s, w.Code, w.Body.String())
		}
	}
	if got := invoiceRow(t, "M78/DP/93"); got.Status != "unpaid" {
		t.Errorf("after refused edits: %q", got.Status)
	}
	if w := callOn(t, r, http.MethodPatch, "/invoice/M78/DP/93", `{"status": "paid", "paid_date": "2093-09-02T00:00:00Z"}`); w.Code != http.StatusOK {
		t.Errorf("paid: %d %s", w.Code, w.Body.String())
	}
}
