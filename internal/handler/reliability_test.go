package handler

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func reliabilityRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/order", PostOrders)
	r.GET("/order", GetOrders)
	r.POST("/item", PostItems)
	r.PATCH("/item/:id", UpdateItems)
	r.DELETE("/item/:id", DeleteItems)
	r.POST("/invoice", PostInvoice)
	return r
}

// Many requests at once, reads and writes mixed, as a page of parallel
// queries plus someone saving does: with a pool of connections every one
// must succeed, none failing as "database is locked".
func TestParallelRequestsDontLock(t *testing.T) {
	r := reliabilityRouter()
	if w := callOn(t, r, http.MethodPost, "/order", `{"id": "PAR/1", "company": "PARALLEL", "date": "2026-12-01T00:00:00Z"}`); w.Code != http.StatusCreated {
		t.Fatalf("order: %d %s", w.Code, w.Body.String())
	}
	var wg sync.WaitGroup
	errs := make(chan string, 200)
	for i := 0; i < 40; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"order_id": "PAR/1", "item_name": "ITEM %d", "size": "", "amount": 1, "price": 1000, "sub_total": 1000}`, i)
			if w := callOn(t, r, http.MethodPost, "/item", body); w.Code != http.StatusCreated {
				errs <- fmt.Sprintf("item %d: %d %s", i, w.Code, w.Body.String())
			}
		}(i)
		go func() {
			defer wg.Done()
			if w := callOn(t, r, http.MethodGet, "/order", ""); w.Code != http.StatusOK {
				errs <- fmt.Sprintf("list: %d %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	var n int64
	Connect().Model(&dto.Items{}).Where("order_id = ?", "PAR/1").Count(&n)
	if n != 40 {
		t.Errorf("items saved: %d, want 40", n)
	}
}

// An item change and its invoices move together: the invoice total always
// equals the items' sum after a create, an edit and a delete.
func TestItemChangesKeepInvoiceTotals(t *testing.T) {
	r := reliabilityRouter()
	callOn(t, r, http.MethodPost, "/order", `{"id": "SYNC/1", "company": "SYNC", "date": "2026-12-01T00:00:00Z"}`)
	if w := callOn(t, r, http.MethodPost, "/invoice", `{"id": "SYNC-INV", "order_id": "SYNC/1", "type": "pelunasan", "status": "unpaid", "tanggal": "2026-12-01T00:00:00Z"}`); w.Code != http.StatusCreated {
		t.Fatalf("invoice: %d %s", w.Code, w.Body.String())
	}
	total := func() int64 {
		var inv dto.Invoice
		Connect().Where("id = ?", "SYNC-INV").First(&inv)
		return inv.Total
	}
	w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "SYNC/1", "item_name": "APRON", "size": "", "amount": 2, "price": 5000, "sub_total": 10000}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("item: %d %s", w.Code, w.Body.String())
	}
	if got := total(); got != 10000 {
		t.Errorf("after create: total %d, want 10000", got)
	}
	var item dto.Items
	Connect().Where("order_id = ?", "SYNC/1").First(&item)
	if w := callOn(t, r, http.MethodPatch, fmt.Sprintf("/item/%d", item.Id), `{"amount": 3, "sub_total": 15000}`); w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body.String())
	}
	if got := total(); got != 15000 {
		t.Errorf("after edit: total %d, want 15000", got)
	}
	if w := callOn(t, r, http.MethodDelete, fmt.Sprintf("/item/%d", item.Id), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if got := total(); got != 0 {
		t.Errorf("after delete: total %d, want 0", got)
	}
	if w := callOn(t, r, http.MethodDelete, fmt.Sprintf("/item/%d", item.Id), ""); w.Code != http.StatusNotFound {
		t.Errorf("delete again: %d, want 404", w.Code)
	}
}

// A create that fails for a reason other than a duplicate number says so,
// instead of "already exists".
func TestCreateErrorsSayWhatWentWrong(t *testing.T) {
	r := reliabilityRouter()
	callOn(t, r, http.MethodPost, "/order", `{"id": "ERR/1", "company": "ERR", "date": "2026-12-01T00:00:00Z"}`)
	if w := callOn(t, r, http.MethodPost, "/order", `{"id": "ERR/1", "company": "ERR", "date": "2026-12-01T00:00:00Z"}`); w.Code != http.StatusConflict {
		t.Errorf("duplicate order: %d, want 409", w.Code)
	}
	// A client that doesn't exist is a broken link, not a duplicate.
	if w := callOn(t, r, http.MethodPost, "/order", `{"id": "ERR/2", "company": "ERR", "date": "2026-12-01T00:00:00Z", "client_id": 999999}`); w.Code != http.StatusBadRequest {
		t.Errorf("order with a missing client: %d %s, want 400", w.Code, w.Body.String())
	}
}

// Two people adding the same client at the same moment make one client:
// the name check runs in the transaction that adds it, so the second sees
// the first (there's no unique index on names to catch it).
func TestSameClientAddedAtOnceIsAddedOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/client", PostClient)
	r.PATCH("/client/:id", UpdateClient)

	var wg sync.WaitGroup
	codes := make(chan int, 20)
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			codes <- callOn(t, r, http.MethodPost, "/client", `{"client_name": "PT KEMBAR RACE"}`).Code
		}()
		go func(i int) {
			defer wg.Done()
			// Renames racing to the same name as the new ones.
			renamed := dto.Client{ClientName: fmt.Sprintf("PT RACE TMP %d", i)}
			Connect().Create(&renamed)
			codes <- callOn(t, r, http.MethodPatch, fmt.Sprintf("/client/%d", renamed.Id), `{"client_name": "pt kembar race"}`).Code
		}(i)
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusCreated && code != http.StatusOK && code != http.StatusConflict {
			t.Errorf("unexpected status %d", code)
		}
	}
	var names []string
	Connect().Model(&dto.Client{}).Where("UPPER(client_name) = ?", "PT KEMBAR RACE").Pluck("client_name", &names)
	if len(names) != 1 {
		t.Errorf("%d clients named PT KEMBAR RACE: %v", len(names), names)
	}
}
