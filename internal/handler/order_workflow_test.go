package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func workflowRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/item", PostItems)
	r.PATCH("/item/:id", UpdateItems)
	r.DELETE("/item/:id", DeleteItems)
	r.PATCH("/order/*id", UpdateOrders)
	r.POST("/delivery", PostDelivery)
	r.PATCH("/invoice/*id", UpdateInvoice)
	r.POST("/bukti-kas/batch", PostBuktiKasBatch)
	return r
}

func invoiceRow(t *testing.T, id string) dto.Invoice {
	t.Helper()
	var inv dto.Invoice
	if err := Connect().Where("id = ?", id).First(&inv).Error; err != nil {
		t.Fatalf("invoice %s: %v", id, err)
	}
	return inv
}

// Item changes from any screen keep the order's invoices in line: an unpaid
// DP keeps its percentage, the Pelunasan takes the DP's amount.
func TestItemChangesSyncInvoices(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 1, 5, 0, 0, 0, 0, time.UTC)
	dp, zero := int64(500), int64(0)
	seed(t, &dto.Orders{Id: "970/KMA/93", Date: date})
	seed(t, &dto.Items{OrderId: "970/KMA/93", ItemName: "KAOS", Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Invoice{Id: "970/DP/93", OrderId: "970/KMA/93", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})
	seed(t, &dto.Invoice{Id: "970/PL/93", OrderId: "970/KMA/93", Type: "pelunasan", Total: 1000, DownPayment: &dp, Discount: &zero, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})

	w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "970/KMA/93", "item_name": "TOPI", "amount": 10, "price": 100, "sub_total": 1000}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("add item: %d %s", w.Code, w.Body.String())
	}
	d, p := invoiceRow(t, "970/DP/93"), invoiceRow(t, "970/PL/93")
	if d.Total != 2000 || *d.DownPayment != 1000 || p.Total != 2000 || *p.DownPayment != 1000 || p.ArReceivable != 1000 {
		t.Fatalf("after add: dp %d/%d, pelunasan %d/%d/%d", d.Total, *d.DownPayment, p.Total, *p.DownPayment, p.ArReceivable)
	}
	var topi dto.Items
	Connect().Where("order_id = ? AND item_name = ?", "970/KMA/93", "TOPI").First(&topi)
	if w := callOn(t, r, http.MethodDelete, "/item/"+itoa(uint(topi.Id)), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete item: %d %s", w.Code, w.Body.String())
	}
	if d := invoiceRow(t, "970/DP/93"); d.Total != 1000 || *d.DownPayment != 500 {
		t.Fatalf("after delete: dp %d/%d", d.Total, *d.DownPayment)
	}

	// A cancelled order takes no item changes and no new delivery.
	callOn(t, r, http.MethodPatch, "/order/970%2FKMA%2F93", `{"cancelled_at": "2093-02-01T00:00:00Z"}`)
	if w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "970/KMA/93", "item_name": "TOPI", "amount": 1, "price": 1, "sub_total": 1}`); w.Code != http.StatusConflict {
		t.Fatalf("item on a cancelled order: %d", w.Code)
	}
	if w := callOn(t, r, http.MethodPost, "/delivery", `{"id": "970/DO/93", "type": "do", "address": "X", "date": "2093-02-02T00:00:00Z", "order_id": "970/KMA/93"}`); w.Code != http.StatusConflict {
		t.Fatalf("delivery for a cancelled order: %d %s", w.Code, w.Body.String())
	}
}

// A Bukti Kas line linked to an invoice pays it (dated the Bukti Kas), the
// invoice can't then be marked unpaid by hand, and unlinking makes it unpaid
// again. A paid invoice can't be linked.
func TestBuktiKasPaysInvoice(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 3, 1, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "971/KMA/93", Date: date})
	seed(t, &dto.Invoice{Id: "971/PL/93", OrderId: "971/KMA/93", Type: "pelunasan", Total: 800, Remaining: 800, ArReceivable: 800, Tanggal: date, Status: "unpaid"})
	seed(t, &dto.Invoice{Id: "972/PL/93", OrderId: "971/KMA/93", Type: "dp", Total: 800, Tanggal: date, Status: "paid"})

	w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "90/BK/KMA/93", "date": "2093-03-10"}], "item_create": [{"header_id": "90/BK/KMA/93", "description": "PELUNASAN TUNAI", "price": 800, "invoice_id": "971/PL/93"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	inv := invoiceRow(t, "971/PL/93")
	if inv.Status != "paid" || inv.PaidDate == nil || inv.PaidDate.Format("2006-01-02") != "2093-03-10" {
		t.Fatalf("not paid by the line: %s %v", inv.Status, inv.PaidDate)
	}
	var line dto.BuktiKasItem
	Connect().Where("invoice_id = ?", "971/PL/93").First(&line)
	if line.OrderId == nil || *line.OrderId != "971/KMA/93" {
		t.Fatalf("line didn't take the invoice's order: %v", line.OrderId)
	}
	if w := callOn(t, r, http.MethodPatch, "/invoice/971%2FPL%2F93", `{"status": "unpaid"}`); w.Code != http.StatusConflict {
		t.Fatalf("manual unpaid while linked: %d", w.Code)
	}
	// The line that paid it can still be edited (its description, amount)
	// while it keeps paying the same invoice.
	w = callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"description": "PELUNASAN TRANSFER", "invoice_id": "971/PL/93"}}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("edit the paying line: %d %s", w.Code, w.Body.String())
	}
	if invoiceRow(t, "971/PL/93").Status != "paid" {
		t.Fatal("editing the paying line unpaid its invoice")
	}
	// A new Bukti Kas date moves the paid date.
	callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"header_update": [{"id": "90/BK/KMA/93", "date": "2093-03-12", "description": ""}]}`)
	if d := invoiceRow(t, "971/PL/93").PaidDate; d == nil || d.Format("2006-01-02") != "2093-03-12" {
		t.Fatalf("paid date didn't follow: %v", d)
	}
	// Unlinking makes it unpaid again.
	w = callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"invoice_id": null}}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "971/PL/93"); inv.Status != "unpaid" || inv.PaidDate != nil {
		t.Fatalf("after unlink: %s %v", inv.Status, inv.PaidDate)
	}
	// An invoice already paid another way can't be linked.
	w = callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"invoice_id": "972/PL/93"}}]}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already marked paid") {
		t.Fatalf("link to a paid invoice: %d %s", w.Code, w.Body.String())
	}
	// Deleting a linked line unpays.
	callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"invoice_id": "971/PL/93"}}]}`)
	if invoiceRow(t, "971/PL/93").Status != "paid" {
		t.Fatal("relink didn't pay")
	}
	callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_delete": [`+itoa(line.Id)+`]}`)
	if invoiceRow(t, "971/PL/93").Status != "unpaid" {
		t.Fatal("deleting the line didn't unpay")
	}
}

// An invoice paid in instalments: each Bukti Kas line pays part of it, it
// stays unpaid until they add up to its amount, and the line that completes
// it dates the payment. Meanwhile it can't be marked paid by hand.
func TestBuktiKasPaysInvoiceInParts(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 4, 1, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "973/KMA/93", Date: date})
	seed(t, &dto.Invoice{Id: "973/PL/93", OrderId: "973/KMA/93", Type: "pelunasan", Total: 600, Remaining: 600, ArReceivable: 600, Tanggal: date, Status: "unpaid"})

	w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "91/BK/KMA/93", "date": "2093-04-10"}], "item_create": [{"header_id": "91/BK/KMA/93", "description": "CICILAN 1", "price": 200, "invoice_id": "973/PL/93"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("first instalment: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "973/PL/93"); inv.Status != "unpaid" || inv.PaidDate != nil {
		t.Fatalf("paid by part of it: %s %v", inv.Status, inv.PaidDate)
	}
	if w := callOn(t, r, http.MethodPatch, "/invoice/973%2FPL%2F93", `{"status": "paid", "paid_date": "2093-04-11T00:00:00Z"}`); w.Code != http.StatusConflict {
		t.Fatalf("marked paid by hand while paid in parts: %d", w.Code)
	}
	w = callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "92/BK/KMA/93", "date": "2093-04-20"}], "item_create": [{"header_id": "92/BK/KMA/93", "description": "CICILAN 2", "price": 400, "invoice_id": "973/PL/93"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("second instalment: %d %s", w.Code, w.Body.String())
	}
	inv := invoiceRow(t, "973/PL/93")
	if inv.Status != "paid" || inv.PaidDate == nil || inv.PaidDate.Format("2006-01-02") != "2093-04-20" {
		t.Fatalf("not paid by the last instalment: %s %v", inv.Status, inv.PaidDate)
	}
	// A third line, once it's paid in full, is refused.
	w = callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_create": [{"header_id": "92/BK/KMA/93", "description": "LAGI", "price": 1, "invoice_id": "973/PL/93"}]}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("a line past the full amount: %d %s", w.Code, w.Body.String())
	}
	// Taking the last instalment away leaves it part paid again.
	var last dto.BuktiKasItem
	Connect().Where("header_id = ?", "92/BK/KMA/93").First(&last)
	callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"item_delete": [`+itoa(last.Id)+`]}`)
	if inv := invoiceRow(t, "973/PL/93"); inv.Status != "unpaid" || inv.PaidDate != nil {
		t.Fatalf("after deleting the last instalment: %s %v", inv.Status, inv.PaidDate)
	}
}

// An invoice its Bukti Kas lines pay in full follows its amount: raised past
// what the lines add up to, it's unpaid again (it stayed paid, and the gap
// counted as cash in); lowered back, they cover it and it's paid.
func TestLinePaidInvoiceFollowsItsAmount(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 5, 1, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "974/KMA/93", Date: date})
	dp := int64(500)
	seed(t, &dto.Invoice{Id: "974/DP/93", OrderId: "974/KMA/93", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})
	w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "93/BK/KMA/93", "date": "2093-05-10"}], "item_create": [{"header_id": "93/BK/KMA/93", "description": "DP", "price": 500, "invoice_id": "974/DP/93"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("paying the DP: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "974/DP/93"); inv.Status != "paid" {
		t.Fatalf("not paid by its line: %s", inv.Status)
	}
	if w := callOn(t, r, http.MethodPatch, "/invoice/974%2FDP%2F93", `{"down_payment": 600, "remaining": 400, "ar_receivable": 400}`); w.Code != http.StatusOK {
		t.Fatalf("raising the DP: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "974/DP/93"); inv.Status != "unpaid" || inv.PaidDate != nil {
		t.Fatalf("raised past its line, still %s %v", inv.Status, inv.PaidDate)
	}
	if w := callOn(t, r, http.MethodPatch, "/invoice/974%2FDP%2F93", `{"down_payment": 500, "remaining": 500, "ar_receivable": 500}`); w.Code != http.StatusOK {
		t.Fatalf("lowering the DP: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "974/DP/93"); inv.Status != "paid" || inv.PaidDate == nil || inv.PaidDate.Format("2006-01-02") != "2093-05-10" {
		t.Fatalf("covered again, but %s %v", inv.Status, inv.PaidDate)
	}
}

// A DP's new percentage reaches its Pelunasan (it kept asking for what was
// left after the old DP, so a line paying the new amount left it unpaid),
// and a discount saved on one of the pair is the other's too.
func TestPelunasanFollowsItsDP(t *testing.T) {
	r := workflowRouter()
	date := time.Date(2093, 6, 1, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "975/KMA/93", Date: date})
	size := "M"
	seed(t, &dto.Items{OrderId: "975/KMA/93", ItemName: "KAOS", Size: &size, Amount: 10, Price: 100, SubTotal: 1000})
	dp := int64(500)
	seed(t, &dto.Invoice{Id: "975/DP/93", OrderId: "975/KMA/93", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})
	seed(t, &dto.Invoice{Id: "975/PL/93", OrderId: "975/KMA/93", Type: "pelunasan", Total: 1000, DownPayment: &dp, Remaining: 500, ArReceivable: 500, Tanggal: date, Status: "unpaid"})

	if w := callOn(t, r, http.MethodPatch, "/invoice/975%2FDP%2F93", `{"down_payment": 600, "remaining": 400, "ar_receivable": 400}`); w.Code != http.StatusOK {
		t.Fatalf("DP to 60%%: %d %s", w.Code, w.Body.String())
	}
	if pl := invoiceRow(t, "975/PL/93"); pl.DownPayment == nil || *pl.DownPayment != 600 || pl.ArReceivable != 400 {
		t.Fatalf("Pelunasan after the DP changed: dp %v, ar %d", pl.DownPayment, pl.ArReceivable)
	}
	w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "94/BK/KMA/93", "date": "2093-06-10"}], "item_create": [{"header_id": "94/BK/KMA/93", "description": "PELUNASAN", "price": 400, "invoice_id": "975/PL/93"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("paying the Pelunasan: %d %s", w.Code, w.Body.String())
	}
	if pl := invoiceRow(t, "975/PL/93"); pl.Status != "paid" {
		t.Fatalf("a line for what's left didn't pay it: %s", pl.Status)
	}

	if w := callOn(t, r, http.MethodPatch, "/invoice/975%2FDP%2F93", `{"discount": 100}`); w.Code != http.StatusOK {
		t.Fatalf("a discount on the DP: %d %s", w.Code, w.Body.String())
	}
	pl := invoiceRow(t, "975/PL/93")
	if pl.Discount == nil || *pl.Discount != 100 || pl.ArReceivable != 300 {
		t.Fatalf("Pelunasan after the DP's discount: discount %v, ar %d", pl.Discount, pl.ArReceivable)
	}
	// Now asking 300 with 400 of lines: still paid.
	if pl.Status != "paid" {
		t.Fatalf("over-covered, but %s", pl.Status)
	}
}
