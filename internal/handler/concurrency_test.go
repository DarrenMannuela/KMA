package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

// Rules that keep two people working on the same records from leaving
// them in a state neither of them meant.

func concurrencyRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/invoice", PostInvoice)
	r.PATCH("/invoice/*id", UpdateInvoice)
	r.DELETE("/invoice/*id", DeleteInvoice)
	r.POST("/delivery-item", PostDeliveryItem)
	r.PATCH("/delivery-item/:id", UpdateDeliveryItem)
	r.POST("/finance/batch", PostFinanceBatch)
	r.POST("/bukti-kas/batch", PostBuktiKasBatch)
	r.GET("/invoice-sheet", GetInvoiceSheet)
	r.PUT("/invoice-sheet", PutInvoiceSheet)
	r.POST("/trash/:id/restore", RestoreDeleted)
	return r
}

// An order has one DP invoice and one Pelunasan: a second of either, made
// from another screen, is refused instead of being silently rewritten.
func TestOneInvoiceOfEachTypePerOrder(t *testing.T) {
	r := concurrencyRouter()
	date := time.Date(2094, 1, 5, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "980/KMA/94", Date: date}, &dto.Orders{Id: "981/KMA/94", Date: date})
	body := func(id, order, typ string) string {
		return `{"id": "` + id + `", "order_id": "` + order + `", "type": "` + typ + `", "kepada_yth": "X", "untuk": "X", "alamat": "X", "tanggal": "2094-01-05T00:00:00Z", "status": "unpaid"}`
	}
	if w := callOn(t, r, http.MethodPost, "/invoice", body("980/DP/94", "980/KMA/94", "dp")); w.Code != http.StatusCreated {
		t.Fatalf("first DP: %d %s", w.Code, w.Body.String())
	}
	w := callOn(t, r, http.MethodPost, "/invoice", body("980/DP2/94", "980/KMA/94", "dp"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already has a DP invoice (980/DP/94)") {
		t.Fatalf("second DP: %d %s", w.Code, w.Body.String())
	}
	if w := callOn(t, r, http.MethodPost, "/invoice", body("980/PL/94", "980/KMA/94", "pelunasan")); w.Code != http.StatusCreated {
		t.Fatalf("Pelunasan: %d %s", w.Code, w.Body.String())
	}
	// Turning the Pelunasan into a second DP is refused too…
	w = callOn(t, r, http.MethodPatch, "/invoice/980/PL/94", `{"type": "dp"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("Pelunasan to DP: %d %s", w.Code, w.Body.String())
	}
	// …and so is an unknown type.
	if w := callOn(t, r, http.MethodPost, "/invoice", body("981/X/94", "981/KMA/94", "full")); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown type: %d %s", w.Code, w.Body.String())
	}
	// Moving the DP to an order without one is fine.
	if w := callOn(t, r, http.MethodPatch, "/invoice/980/DP/94", `{"order_id": "981/KMA/94"}`); w.Code != http.StatusOK {
		t.Fatalf("move DP: %d %s", w.Code, w.Body.String())
	}
	// Saving an invoice someone else deleted meanwhile says so.
	if w := callOn(t, r, http.MethodPatch, "/invoice/980/NONE/94", `{"untuk": "Y"}`); w.Code != http.StatusNotFound {
		t.Fatalf("missing invoice: %d %s", w.Code, w.Body.String())
	}
}

// A DO can't deliver more of an item than its order has, counted across
// all the order's deliveries; something not on the order isn't counted.
func TestDeliveriesStopAtTheOrderedQuantity(t *testing.T) {
	r := concurrencyRouter()
	date := time.Date(2094, 2, 5, 0, 0, 0, 0, time.UTC)
	order := "982/KMA/94"
	size := "L"
	seed(t, &dto.Orders{Id: order, Date: date})
	seed(t, &dto.Items{OrderId: order, ItemName: "KAOS", Size: &size, Amount: 10, Price: 100, SubTotal: 1000})
	seed(t, &dto.Delivery{Id: "982/DO1/94", Type: "DO", OrderId: &order, Date: date}, &dto.Delivery{Id: "982/DO2/94", Type: "DO", OrderId: &order, Date: date})

	line := func(do string, n int) string {
		return `{"delivery_id": "` + do + `", "item_name": "KAOS", "size": "L", "amount": ` + itoa(uint(n)) + `}`
	}
	w := callOn(t, r, http.MethodPost, "/delivery-item", line("982/DO1/94", 6))
	if w.Code != http.StatusCreated {
		t.Fatalf("first 6: %d %s", w.Code, w.Body.String())
	}
	var first dto.DeliveryItem
	json.Unmarshal(w.Body.Bytes(), &first)
	// The second DO's 6 would make 12 of 10.
	w = callOn(t, r, http.MethodPost, "/delivery-item", line("982/DO2/94", 6))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "would deliver 12 in all") {
		t.Fatalf("over: %d %s", w.Code, w.Body.String())
	}
	if w := callOn(t, r, http.MethodPost, "/delivery-item", line("982/DO2/94", 4)); w.Code != http.StatusCreated {
		t.Fatalf("the last 4: %d %s", w.Code, w.Body.String())
	}
	// Raising the first line past what's left is refused; lowering is fine.
	if w := callOn(t, r, http.MethodPatch, "/delivery-item/"+itoa(uint(first.Id)), `{"amount": 7}`); w.Code != http.StatusConflict {
		t.Fatalf("raise: %d %s", w.Code, w.Body.String())
	}
	w = callOn(t, r, http.MethodPatch, "/delivery-item/"+itoa(uint(first.Id)), `{"amount": 5}`)
	if w.Code != http.StatusOK {
		t.Fatalf("lower: %d %s", w.Code, w.Body.String())
	}
	// An edit sends one field; the others stay as stored.
	var after dto.DeliveryItem
	json.Unmarshal(w.Body.Bytes(), &after)
	if after.ItemName != "KAOS" || after.Size == nil || *after.Size != "L" || after.DeliveryId != "982/DO1/94" {
		t.Fatalf("partial edit changed other fields: %+v", after)
	}
	// Something extra (not on the order) isn't counted.
	if w := callOn(t, r, http.MethodPost, "/delivery-item", `{"delivery_id": "982/DO2/94", "item_name": "BONUS", "amount": 50}`); w.Code != http.StatusCreated {
		t.Fatalf("extra: %d %s", w.Code, w.Body.String())
	}
	// Editing a line someone deleted doesn't bring it back.
	Connect().Where("id = ?", first.Id).Delete(&dto.DeliveryItem{})
	if w := callOn(t, r, http.MethodPatch, "/delivery-item/"+itoa(uint(first.Id)), `{"amount": 1}`); w.Code != http.StatusNotFound {
		t.Fatalf("deleted line: %d %s", w.Code, w.Body.String())
	}
	if n := count(t, &dto.DeliveryItem{}, "id = ?", first.Id); n != 0 {
		t.Fatal("the deleted line came back")
	}
}

// A Kas Bon line edit writes only what was sent, and never brings back a
// line someone deleted; a line can't point at an order that isn't there.
func TestKasBonLineEdits(t *testing.T) {
	sup := testSupplier(t)
	batch(t, `{"new_headers": [{"id": "05/KB/94", "date": "2094-03-01", "description": "A"}],
		"production_create": [{"header_id": "05/KB/94", "material_name": "KAIN", "price": 100, "si_unit": "m", "amount": 2, "supplier_id": `+sup+`}]}`, http.StatusOK)
	var line dto.ProductionItem
	Connect().Where("header_id = ?", "05/KB/94").First(&line)

	// Someone else changes the price; this edit only renames.
	Connect().Model(&dto.ProductionItem{}).Where("id = ?", line.Id).Update("price", 250)
	batch(t, `{"production_update": [{"id": `+itoa(line.Id)+`, "fields": {"material_name": "KAIN 2"}}]}`, http.StatusOK)
	var now dto.ProductionItem
	Connect().First(&now, line.Id)
	if now.Price != 250 || now.MaterialName != "KAIN 2" {
		t.Fatalf("edit overwrote the other change: %+v", now)
	}

	// The date alone changes the date alone.
	Connect().Model(&dto.FinanceHeader{}).Where("id = ?", "05/KB/94").Update("description", "B")
	batch(t, `{"header_update": [{"id": "05/KB/94", "date": "2094-03-02"}]}`, http.StatusOK)
	var h dto.FinanceHeader
	Connect().Where("id = ?", "05/KB/94").First(&h)
	if h.Date != "2094-03-02" || h.Description != "B" {
		t.Fatalf("header: %+v", h)
	}

	batch(t, `{"production_update": [{"id": `+itoa(line.Id)+`, "fields": {"order_id": "NO-SUCH/KMA/94"}}]}`, http.StatusBadRequest)

	Connect().Where("id = ?", line.Id).Delete(&dto.ProductionItem{})
	batch(t, `{"production_update": [{"id": `+itoa(line.Id)+`, "fields": {"price": 1}}]}`, http.StatusNotFound)
	if n := count(t, &dto.ProductionItem{}, "id = ?", line.Id); n != 0 {
		t.Fatal("the deleted line came back")
	}
}

// A Kas Bon line, added or edited, can't name an order or a Kas Bon that
// isn't there (cost lines link an order without a foreign key); no order at
// all is fine. A refused batch saves nothing.
func TestKasBonLineNeedsARealOrderAndKasBon(t *testing.T) {
	sup := testSupplier(t)
	res := batch(t, `{"new_headers": [{"id": "06/KB/94", "date": "2094-03-01", "description": "A"}],
		"production_create": [{"header_id": "06/KB/94", "material_name": "KAIN", "price": 100, "si_unit": "m", "amount": 2, "supplier_id": `+sup+`}],
		"operation_create": [{"header_id": "06/KB/94", "category": "LISTRIK", "description": "PLN", "price": 100}]}`, http.StatusOK)
	prod, op := itoa(res.Production[0].Id), itoa(res.Operation[0].Id)

	for _, body := range []string{
		`{"production_create": [{"header_id": "06/KB/94", "material_name": "KAIN", "price": 100, "si_unit": "m", "amount": 1, "supplier_id": ` + sup + `, "order_id": "NO-SUCH/KMA/94"}]}`,
		`{"operation_create": [{"header_id": "06/KB/94", "category": "LISTRIK", "description": "PLN", "price": 100, "order_id": "NO-SUCH/KMA/94"}]}`,
		`{"production_update": [{"id": ` + prod + `, "fields": {"order_id": "NO-SUCH/KMA/94"}}]}`,
		`{"operation_update": [{"id": ` + op + `, "fields": {"order_id": "NO-SUCH/KMA/94"}}]}`,
		`{"production_create": [{"header_id": "GONE/KB/94", "material_name": "X", "price": 1, "si_unit": "m", "amount": 1, "supplier_id": ` + sup + `}]}`,
		`{"operation_create": [{"header_id": "GONE/KB/94", "category": "X", "price": 1}]}`,
	} {
		w := callOn(t, financeRouter(), http.MethodPost, "/finance/batch", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "doesn't exist") {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if prodN, opN := countLines("06/KB/94"); prodN != 1 || opN != 1 {
		t.Fatalf("a refused line was saved: %d production, %d operation", prodN, opN)
	}
	if n := count(t, &dto.ProductionItem{}, "order_id = ?", "NO-SUCH/KMA/94") + count(t, &dto.OperationItem{}, "order_id = ?", "NO-SUCH/KMA/94"); n != 0 {
		t.Fatal("a refused edit was saved")
	}

	batch(t, `{"production_update": [{"id": `+prod+`, "fields": {"order_id": null}}],
		"operation_update": [{"id": `+op+`, "fields": {"order_id": null}}]}`, http.StatusOK)
}

// A layout save based on an older version is refused with the current one.
func TestInvoiceSheetRefusesAStaleSave(t *testing.T) {
	r := concurrencyRouter()
	date := time.Date(2094, 4, 5, 0, 0, 0, 0, time.UTC)
	seed(t, &dto.Orders{Id: "983/KMA/94", Date: date})
	seed(t, &dto.Invoice{Id: "983/DP/94", OrderId: "983/KMA/94", Type: "dp", Tanggal: date, Status: "unpaid"})
	q := "/invoice-sheet?invoice_id=" + url.QueryEscape("983/DP/94")

	// Two editors open it with nothing saved (base null); the first saves.
	w := callOn(t, r, http.MethodPut, q, `{"settings": {"cols": {"a": {"bold": true}}}, "base": null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("first: %d %s", w.Code, w.Body.String())
	}
	var saved struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	json.Unmarshal(w.Body.Bytes(), &saved)
	// The second, still based on "nothing saved", is refused with the first's.
	w = callOn(t, r, http.MethodPut, q, `{"settings": {"cols": {"b": {"bold": true}}}, "base": null}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"a"`) {
		t.Fatalf("stale: %d %s", w.Code, w.Body.String())
	}
	// Based on the current version, it goes through.
	stamp, _ := json.Marshal(saved.UpdatedAt)
	if w := callOn(t, r, http.MethodPut, q, `{"settings": {"cols": {"b": {"bold": true}}}, "base": `+string(stamp)+`}`); w.Code != http.StatusOK {
		t.Fatalf("current: %d %s", w.Code, w.Body.String())
	}
	// Without a base (an older page), it saves as before.
	if w := callOn(t, r, http.MethodPut, q, `{"settings": {"cols": {"c": {"bold": true}}}}`); w.Code != http.StatusOK {
		t.Fatalf("no base: %d %s", w.Code, w.Body.String())
	}
	// A save for an invoice that's gone leaves nothing behind.
	Connect().Where("id = ?", "983/DP/94").Delete(&dto.Invoice{})
	Connect().Where("invoice_id = ?", "983/DP/94").Delete(&dto.InvoiceSheet{})
	if w := callOn(t, r, http.MethodPut, q, `{"settings": {"cols": {"d": {"bold": true}}}}`); w.Code != http.StatusNotFound {
		t.Fatalf("gone: %d %s", w.Code, w.Body.String())
	}
	if n := count(t, &dto.InvoiceSheet{}, "invoice_id = ?", "983/DP/94"); n != 0 {
		t.Fatal("a layout was saved for a deleted invoice")
	}
}

// Undoing an invoice's delete links back the Bukti Kas line that paid it;
// a second Undo of the same delete finds nothing to put back.
func TestUndoKeepsTheInvoicePayment(t *testing.T) {
	r := concurrencyRouter()
	date := time.Date(2094, 5, 5, 0, 0, 0, 0, time.UTC)
	dp := int64(0)
	seed(t, &dto.Orders{Id: "984/KMA/94", Date: date})
	seed(t, &dto.Invoice{Id: "984/INV/94", OrderId: "984/KMA/94", Type: "dp", Total: 1000, DownPayment: &dp, Remaining: 1000, ArReceivable: 1000, Tanggal: date, Status: "unpaid"})
	w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "984/BK/94", "date": "2094-05-06", "description": ""}],
		"item_create": [{"header_id": "984/BK/94", "description": "paid", "price": 1000, "invoice_id": "984/INV/94"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("pay: %d %s", w.Code, w.Body.String())
	}
	if inv := invoiceRow(t, "984/INV/94"); inv.Status != "paid" {
		t.Fatalf("not paid: %s", inv.Status)
	}
	// A second full payment linked to it is refused.
	w = callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"headers": [{"id": "984/BK/94", "date": "2094-05-06"}],
		"item_create": [{"header_id": "984/BK/94", "description": "again", "price": 1000, "invoice_id": "984/INV/94"}]}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already fully paid") {
		t.Fatalf("double payment: %d %s", w.Code, w.Body.String())
	}

	restoreId := deleteForRestore(t, r, "/invoice/984/INV/94")
	if n := count(t, &dto.BuktiKasItem{}, "invoice_id = ?", "984/INV/94"); n != 0 {
		t.Fatal("the line still points at the deleted invoice")
	}
	restore(t, r, restoreId, http.StatusOK)
	if n := count(t, &dto.BuktiKasItem{}, "invoice_id = ?", "984/INV/94"); n != 1 {
		t.Fatalf("after undo %d lines pay it, want 1", n)
	}
	if inv := invoiceRow(t, "984/INV/94"); inv.Status != "paid" {
		t.Fatalf("after undo: %s", inv.Status)
	}
	restore(t, r, restoreId, http.StatusNotFound)
}

// An invoice made from a form opened before the items changed still
// follows the items as they are now.
func TestANewInvoiceFollowsTheCurrentItems(t *testing.T) {
	r := concurrencyRouter()
	date := time.Date(2094, 6, 5, 0, 0, 0, 0, time.UTC)
	dp := int64(500)
	seed(t, &dto.Orders{Id: "985/KMA/94", Date: date})
	seed(t, &dto.Items{OrderId: "985/KMA/94", ItemName: "KAOS", Amount: 15, Price: 100, SubTotal: 1500})
	seed(t, &dto.Invoice{Id: "985/DP/94", OrderId: "985/KMA/94", Type: "dp", Total: 1500, DownPayment: &dp, Remaining: 1000, ArReceivable: 1000, Tanggal: date, Status: "paid"})
	// The Pelunasan form opened when the items came to 1000.
	w := callOn(t, r, http.MethodPost, "/invoice", `{"id": "985/PL/94", "order_id": "985/KMA/94", "type": "pelunasan", "kepada_yth": "X", "untuk": "X", "alamat": "X",
		"total": 1000, "down_payment": 500, "remaining": 500, "ar_receivable": 500, "tanggal": "2094-06-05T00:00:00Z", "status": "unpaid"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var got dto.Invoice
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Total != 1500 || *got.DownPayment != 500 || got.ArReceivable != 1000 {
		t.Fatalf("answered %d/%d/%d, want 1500/500/1000", got.Total, *got.DownPayment, got.ArReceivable)
	}
	if inv := invoiceRow(t, "985/PL/94"); inv.Total != 1500 || inv.ArReceivable != 1000 {
		t.Fatalf("stored %d/%d", inv.Total, inv.ArReceivable)
	}
}
