package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

// The test router signs every request in as the person its X-Test-User
// header names (Andi, user 7, when it names nobody).
func historyRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		name := c.GetHeader("X-Test-User")
		id := uint(7)
		if name == "" {
			name = "Andi"
		} else {
			id = 100 + uint(name[0])
		}
		c.Set("user_id", id)
		c.Set("user_name", name)
	})
	r.POST("/order", PostOrders)
	r.PATCH("/order/*id", UpdateOrders)
	r.DELETE("/order/*id", DeleteOrders)
	r.POST("/item", PostItems)
	r.PATCH("/item/:id", UpdateItems)
	r.DELETE("/item/:id", DeleteItems)
	r.POST("/invoice", PostInvoice)
	r.PATCH("/invoice/*id", UpdateInvoice)
	r.DELETE("/invoice/*id", DeleteInvoice)
	r.PUT("/invoice-sheet", PutInvoiceSheet)
	r.POST("/delivery", PostDelivery)
	r.PATCH("/delivery/*id", UpdateDelivery)
	r.POST("/delivery-item", PostDeliveryItem)
	r.PATCH("/delivery-item/:id", UpdateDeliveryItem)
	r.DELETE("/delivery-item/:id", DeleteDeliveryItem)
	r.POST("/trash/:id/restore", RestoreDeleted)
	r.POST("/bukti-kas/batch", PostBuktiKasBatch)
	r.GET("/history", GetHistory)
	return r
}

func callAs(t *testing.T, r *gin.Engine, who, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if who != "" {
		req.Header.Set("X-Test-User", who)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func mustCall(t *testing.T, r *gin.Engine, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := callOn(t, r, method, path, body)
	if w.Code != want {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return w
}

func historyOf(t *testing.T, r *gin.Engine, kind, id string) []historyEntry {
	t.Helper()
	w := callOn(t, r, http.MethodGet, "/history?kind="+kind+"&id="+url.QueryEscape(id), "")
	if w.Code != http.StatusOK {
		t.Fatalf("history %s %s: %d %s", kind, id, w.Code, w.Body.String())
	}
	var out struct {
		Entries []historyEntry `json:"entries"`
		More    bool           `json:"more"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Entries
}

// summary reads entries oldest first as "who action subject field:from>to …".
func summary(entries []historyEntry) []string {
	out := make([]string, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		s := e.UserName + " " + e.Action
		if e.Subject != "" {
			s += " " + e.Subject
		}
		var changes []fieldChange
		json.Unmarshal(e.Changes, &changes)
		for _, c := range changes {
			s += " " + c.Field + ":" + string(c.From) + ">" + string(c.To)
		}
		out = append(out, s)
	}
	return out
}

func wantSummary(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("history:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func itemId(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var it dto.Items
	if err := json.Unmarshal(w.Body.Bytes(), &it); err != nil {
		t.Fatal(err)
	}
	return itoa(uint(it.Id))
}

// An order's history says who did what to it, its items, invoices and
// deliveries; an invoice's says what happened to that invoice.
func TestHistoryRecordsWhoChangedWhat(t *testing.T) {
	r := historyRouter()
	seed(t, &dto.Client{ClientName: "PT Satu"})
	var client dto.Client
	Connect().Where("client_name = ?", "PT Satu").First(&client)

	mustCall(t, r, http.MethodPost, "/order", `{"id": "900/KMA/95", "date": "2095-01-05T00:00:00Z", "company": "Satu"}`, http.StatusCreated)
	item := itemId(t, mustCall(t, r, http.MethodPost, "/item", `{"order_id": "900/KMA/95", "item_name": "Kaos", "size": "L", "amount": 50, "price": 20000}`, http.StatusCreated))
	// The same item again adds to it: a change, not a second line.
	mustCall(t, r, http.MethodPost, "/item", `{"order_id": "900/KMA/95", "item_name": "Kaos", "size": "L", "amount": 5, "price": 20000}`, http.StatusCreated)
	mustCall(t, r, http.MethodPost, "/invoice", `{"id": "900/DP/95", "order_id": "900/KMA/95", "type": "dp", "kepada_yth": "X", "untuk": "X", "alamat": "X", "tanggal": "2095-01-05T00:00:00Z", "status": "unpaid", "total": 1100000, "down_payment": 550000}`, http.StatusCreated)
	// Someone else changes the quantity: the invoice's total follows.
	if w := callAs(t, r, "Budi", http.MethodPatch, "/item/"+item, `{"amount": 60}`); w.Code != http.StatusOK {
		t.Fatalf("qty: %d %s", w.Code, w.Body.String())
	}
	mustCall(t, r, http.MethodPatch, "/order/900/KMA/95", `{"company": "Satu Jaya", "client_id": `+itoa(uint(client.Id))+`, "date": "2095-01-05T00:00:00Z"}`, http.StatusOK)
	mustCall(t, r, http.MethodPatch, "/invoice/900/DP/95", `{"status": "paid"}`, http.StatusOK)
	mustCall(t, r, http.MethodPatch, "/order/900/KMA/95", `{"id": "901/KMA/95"}`, http.StatusOK)

	wantSummary(t, summary(historyOf(t, r, "order", "901/KMA/95")),
		`Andi created`,
		`Andi line_added Kaos (L) amount:null>50 price:null>20000`,
		`Andi line_changed Kaos (L) amount:50>55`,
		`Andi created`,
		`Budi line_changed Kaos (L) amount:55>60`,
		`Andi updated company:"Satu">"Satu Jaya" client:null>"PT Satu"`,
		`Andi updated status:"unpaid">"paid"`,
		`Andi renamed id:"900/KMA/95">"901/KMA/95"`,
	)
	// The invoice's own history is only the invoice.
	wantSummary(t, summary(historyOf(t, r, "invoice", "900/DP/95")),
		`Andi created`,
		`Budi recalculated total:1100000>1200000 down_payment:550000>600000`,
		`Andi updated status:"unpaid">"paid"`,
	)
	// Nothing is left under the old number.
	if got := historyOf(t, r, "order", "900/KMA/95"); len(got) != 0 {
		t.Fatalf("old number still has %d entries", len(got))
	}
}

// Quick edits by one person fold into one entry, and an edit undone
// leaves none; someone else's edit, or one after a pause, is its own.
func TestHistoryFoldsQuickEdits(t *testing.T) {
	r := historyRouter()
	now := time.Date(2095, 3, 1, 9, 0, 0, 0, time.UTC)
	historyNow = func() time.Time { return now }
	defer func() { historyNow = time.Now }()

	mustCall(t, r, http.MethodPost, "/order", `{"id": "910/KMA/95", "date": "2095-03-01T00:00:00Z"}`, http.StatusCreated)
	item := itemId(t, mustCall(t, r, http.MethodPost, "/item", `{"order_id": "910/KMA/95", "item_name": "Topi", "amount": 10, "price": 5000}`, http.StatusCreated))
	mustCall(t, r, http.MethodPatch, "/item/"+item, `{"amount": 11}`, http.StatusOK)
	now = now.Add(30 * time.Second)
	mustCall(t, r, http.MethodPatch, "/item/"+item, `{"amount": 12}`, http.StatusOK)
	now = now.Add(30 * time.Second)
	mustCall(t, r, http.MethodPatch, "/item/"+item, `{"amount": 10}`, http.StatusOK) // back to the start
	mustCall(t, r, http.MethodPatch, "/item/"+item, `{"price": 6000}`, http.StatusOK)
	now = now.Add(30 * time.Second)
	mustCall(t, r, http.MethodPatch, "/item/"+item, `{"amount": 20}`, http.StatusOK)
	now = now.Add(5 * time.Minute) // a pause
	mustCall(t, r, http.MethodPatch, "/item/"+item, `{"amount": 25}`, http.StatusOK)
	callAs(t, r, "Budi", http.MethodPatch, "/item/"+item, `{"amount": 30}`)

	wantSummary(t, summary(historyOf(t, r, "order", "910/KMA/95")),
		`Andi created`,
		`Andi line_added Topi amount:null>10 price:null>5000`,
		`Andi line_changed Topi price:5000>6000 amount:10>20`,
		`Andi line_changed Topi amount:20>25`,
		`Budi line_changed Topi amount:25>30`,
	)
}

// Deleting and Undo show in the history, of a delivery's lines too, and a
// cancellation says why and takes the unpaid invoices with it.
func TestHistoryDeletesUndoAndCancelling(t *testing.T) {
	r := historyRouter()
	mustCall(t, r, http.MethodPost, "/order", `{"id": "920/KMA/95", "date": "2095-04-01T00:00:00Z"}`, http.StatusCreated)
	mustCall(t, r, http.MethodPost, "/item", `{"order_id": "920/KMA/95", "item_name": "Apron", "amount": 10, "price": 1000}`, http.StatusCreated)
	mustCall(t, r, http.MethodPost, "/delivery", `{"id": "920/DO/95", "type": "do", "address": "Jl. X", "date": "2095-04-02T00:00:00Z", "order_id": "920/KMA/95"}`, http.StatusCreated)
	var line dto.DeliveryItem
	json.Unmarshal(mustCall(t, r, http.MethodPost, "/delivery-item", `{"delivery_id": "920/DO/95", "item_name": "Apron", "amount": 4, "box_number": 1}`, http.StatusCreated).Body.Bytes(), &line)
	mustCall(t, r, http.MethodPatch, "/delivery-item/"+itoa(uint(line.Id)), `{"amount": 6}`, http.StatusOK)
	mustCall(t, r, http.MethodPatch, "/delivery/920/DO/95", `{"address": "Jl. Y"}`, http.StatusOK)
	w := mustCall(t, r, http.MethodDelete, "/delivery-item/"+itoa(uint(line.Id)), "", http.StatusNoContent)
	mustCall(t, r, http.MethodPost, "/trash/"+w.Header().Get(restoreHeader)+"/restore", "", http.StatusOK)

	wantSummary(t, summary(historyOf(t, r, "delivery", "920/DO/95")),
		`Andi created`,
		`Andi line_added Apron amount:null>4 box_number:null>1`,
		`Andi line_changed Apron amount:4>6`,
		`Andi updated address:"Jl. X">"Jl. Y"`,
		`Andi line_removed Apron amount:6>null box_number:1>null`,
		`Andi line_restored Apron amount:null>6 box_number:null>1`,
	)

	mustCall(t, r, http.MethodPost, "/invoice", `{"id": "920/DP/95", "order_id": "920/KMA/95", "type": "dp", "kepada_yth": "X", "untuk": "X", "alamat": "X", "tanggal": "2095-04-01T00:00:00Z", "status": "unpaid", "total": 10000}`, http.StatusCreated)
	mustCall(t, r, http.MethodPut, "/invoice-sheet?invoice_id="+url.QueryEscape("920/DP/95"), `{"settings": {"bold": {"a1": true}}}`, http.StatusOK)
	mustCall(t, r, http.MethodPut, "/invoice-sheet?invoice_id="+url.QueryEscape("920/DP/95"), `{"settings": {"bold": {"a1": true, "a2": true}}}`, http.StatusOK)
	mustCall(t, r, http.MethodPatch, "/order/920/KMA/95", `{"cancelled_at": "2095-04-03T00:00:00Z", "cancel_reason": "Client pulled out"}`, http.StatusOK)
	mustCall(t, r, http.MethodPatch, "/order/920/KMA/95", `{"cancelled_at": null}`, http.StatusOK)
	w = mustCall(t, r, http.MethodDelete, "/invoice/920/DP/95", "", http.StatusNoContent)
	mustCall(t, r, http.MethodPost, "/trash/"+w.Header().Get(restoreHeader)+"/restore", "", http.StatusOK)

	wantSummary(t, summary(historyOf(t, r, "invoice", "920/DP/95")),
		`Andi created`,
		`Andi formatted`,
		`Andi cancelled`,
		`Andi reactivated`,
		`Andi deleted`,
		`Andi restored`,
	)
	order := summary(historyOf(t, r, "order", "920/KMA/95"))
	if !contains(order, `Andi cancelled cancel_reason:null>"Client pulled out"`) || !contains(order, `Andi reactivated`) {
		t.Fatalf("order history lacks the cancellation:\n  %s", strings.Join(order, "\n  "))
	}

	w = mustCall(t, r, http.MethodDelete, "/order/920/KMA/95", "", http.StatusNoContent)
	order = summary(historyOf(t, r, "order", "920/KMA/95"))
	if order[len(order)-1] != "Andi deleted" {
		t.Fatalf("order delete not recorded: %v", order)
	}
	mustCall(t, r, http.MethodPost, "/trash/"+w.Header().Get(restoreHeader)+"/restore", "", http.StatusOK)
	order = summary(historyOf(t, r, "order", "920/KMA/95"))
	if order[len(order)-1] != "Andi restored" {
		t.Fatalf("order undo not recorded: %v", order)
	}
}

// A refused change leaves no entry: the history is written in the same
// transaction as the change.
func TestHistoryOnlyHoldsWhatHappened(t *testing.T) {
	r := historyRouter()
	mustCall(t, r, http.MethodPost, "/order", `{"id": "930/KMA/95", "date": "2095-05-01T00:00:00Z"}`, http.StatusCreated)
	mustCall(t, r, http.MethodPost, "/item", `{"order_id": "930/KMA/95", "item_name": "Tas", "amount": 2, "price": 1000}`, http.StatusCreated)
	mustCall(t, r, http.MethodPost, "/delivery", `{"id": "930/DO/95", "type": "do", "address": "X", "date": "2095-05-02T00:00:00Z", "order_id": "930/KMA/95"}`, http.StatusCreated)
	// Delivering more than was ordered is refused…
	mustCall(t, r, http.MethodPost, "/delivery-item", `{"delivery_id": "930/DO/95", "item_name": "Tas", "amount": 3}`, http.StatusConflict)
	// …and so is a second order with a taken number.
	mustCall(t, r, http.MethodPost, "/order", `{"id": "930/KMA/95", "date": "2095-05-01T00:00:00Z"}`, http.StatusConflict)
	if got := summary(historyOf(t, r, "delivery", "930/DO/95")); len(got) != 1 {
		t.Fatalf("refused line left an entry: %v", got)
	}
	if n := count(t, &dto.ChangeLog{}, "kind = ? AND record_id = ? AND action = ?", "order", "930/KMA/95", "created"); n != 1 {
		t.Fatalf("%d created entries", n)
	}
}

// An invoice paid (and unpaid again) through a Bukti Kas line shows who
// did it from Finance.
func TestHistoryShowsPaymentsFromFinance(t *testing.T) {
	r := historyRouter()
	mustCall(t, r, http.MethodPost, "/order", `{"id": "950/KMA/95", "date": "2095-07-01T00:00:00Z"}`, http.StatusCreated)
	mustCall(t, r, http.MethodPost, "/invoice", `{"id": "950/PL/95", "order_id": "950/KMA/95", "type": "pelunasan", "kepada_yth": "X", "untuk": "X", "alamat": "X", "tanggal": "2095-07-01T00:00:00Z", "status": "unpaid", "total": 800}`, http.StatusCreated)
	w := callAs(t, r, "Citra", http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "95/BK/KMA/95", "date": "2095-07-10"}], "item_create": [{"header_id": "95/BK/KMA/95", "description": "PELUNASAN", "price": 800, "invoice_id": "950/PL/95"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	var line dto.BuktiKasItem
	Connect().Where("invoice_id = ?", "950/PL/95").First(&line)
	if w := callAs(t, r, "Citra", http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"invoice_id": null}}]}`); w.Code != http.StatusOK {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	got := summary(historyOf(t, r, "invoice", "950/PL/95"))
	// Paid then unpaid by the same person a moment later folds to nothing.
	wantSummary(t, got, `Andi created`)

	historyNow = func() time.Time { return time.Now().Add(-time.Hour) }
	callAs(t, r, "Citra", http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"invoice_id": "950/PL/95"}}]}`)
	historyNow = time.Now
	callAs(t, r, "Citra", http.MethodPost, "/bukti-kas/batch", `{"item_update": [{"id": `+itoa(line.Id)+`, "fields": {"invoice_id": null}}]}`)
	wantSummary(t, summary(historyOf(t, r, "invoice", "950/PL/95")),
		`Andi created`,
		`Citra updated paid_date:null>"2095-07-10T00:00:00Z" status:"unpaid">"paid"`,
		`Citra updated paid_date:"2095-07-10T00:00:00Z">null status:"paid">"unpaid"`,
	)
}

func TestHistoryRefusesBadQueriesAndPages(t *testing.T) {
	r := historyRouter()
	for _, q := range []string{"kind=client&id=1", "kind=order", "kind=&id=x", "kind=order&id=" + strings.Repeat("x", 101)} {
		if w := callOn(t, r, http.MethodGet, "/history?"+q, ""); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), badHistoryMsg) {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body.String())
		}
	}
	mustCall(t, r, http.MethodPost, "/order", `{"id": "940/KMA/95", "date": "2095-06-01T00:00:00Z"}`, http.StatusCreated)
	for _, c := range []string{"A", "B", "C", "D", "E"} {
		callAs(t, r, c, http.MethodPatch, "/order/940/KMA/95", `{"company": "`+c+`"}`)
	}
	var page struct {
		Entries []historyEntry `json:"entries"`
		More    bool           `json:"more"`
	}
	json.Unmarshal(callOn(t, r, http.MethodGet, "/history?kind=order&id=940/KMA/95&limit=4", "").Body.Bytes(), &page)
	if len(page.Entries) != 4 || !page.More || page.Entries[0].UserName != "E" {
		t.Fatalf("first page: %+v", page)
	}
	before := itoa(uint(page.Entries[3].Id))
	json.Unmarshal(callOn(t, r, http.MethodGet, "/history?kind=order&id=940/KMA/95&limit=4&before="+before, "").Body.Bytes(), &page)
	if len(page.Entries) != 2 || page.More || page.Entries[1].Action != "created" {
		t.Fatalf("second page: %+v", page)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
