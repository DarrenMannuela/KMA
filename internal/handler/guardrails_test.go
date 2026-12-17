package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func guardRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/order", PostOrders)
	r.PATCH("/order/*id", UpdateOrders)
	r.POST("/item", PostItems)
	r.PATCH("/item/:id", UpdateItems)
	r.POST("/invoice", PostInvoice)
	r.POST("/finance/batch", PostFinanceBatch)
	r.POST("/bukti-kas/batch", PostBuktiKasBatch)
	return r
}

// Document numbers keep to characters that survive web addresses and file
// names; a stray space around one is trimmed, not refused.
func TestDocumentNumbers(t *testing.T) {
	r := guardRouter()
	for _, bad := range []string{"50%/KMA/26", "A#1", "x?y", "<b>", "", "   ", "a&b", "1234567890123456789012345678901234567890X"} {
		body := fmt.Sprintf(`{"id": %q, "company": "X", "date": "2026-12-01T00:00:00Z"}`, bad)
		if w := callOn(t, r, http.MethodPost, "/order", body); w.Code != http.StatusBadRequest {
			t.Errorf("order id %q: %d, want 400", bad, w.Code)
		}
	}
	w := callOn(t, r, http.MethodPost, "/order", `{"id": "  G-1/KMA/26 (A) ", "company": "X", "date": "2026-12-01T00:00:00Z"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("good id: %d %s", w.Code, w.Body.String())
	}
	var o dto.Orders
	json.Unmarshal(w.Body.Bytes(), &o)
	if o.Id != "G-1/KMA/26 (A)" {
		t.Errorf("id stored as %q, want it trimmed", o.Id)
	}
	// Renaming to a bad number is refused; the order keeps its number.
	if w := callOn(t, r, http.MethodPatch, "/order/G-1%2FKMA%2F26%20(A)", `{"id": "bad%id"}`); w.Code != http.StatusBadRequest {
		t.Errorf("rename to bad id: %d, want 400", w.Code)
	}
	// A Kas Bon number in a batch is checked the same way.
	if w := callOn(t, r, http.MethodPost, "/finance/batch", `{"new_headers": [{"id": "KB%1", "date": "2026-12-01"}]}`); w.Code != http.StatusBadRequest {
		t.Errorf("bad Kas Bon id: %d, want 400", w.Code)
	}
}

// Quantities and prices stay in range, and an item's sub_total is always
// quantity × price, whatever the request says.
func TestItemNumbers(t *testing.T) {
	r := guardRouter()
	callOn(t, r, http.MethodPost, "/order", `{"id": "G-2/KMA/26", "company": "X", "date": "2026-12-01T00:00:00Z"}`)
	for _, body := range []string{
		`{"order_id": "G-2/KMA/26", "item_name": "A", "size": "", "amount": -3, "price": 1000}`,
		`{"order_id": "G-2/KMA/26", "item_name": "A", "size": "", "amount": 0, "price": 1000}`,
		`{"order_id": "G-2/KMA/26", "item_name": "A", "size": "", "amount": 2000000, "price": 1000}`,
		`{"order_id": "G-2/KMA/26", "item_name": "A", "size": "", "amount": 1, "price": -5}`,
		`{"order_id": "G-2/KMA/26", "item_name": "A", "size": "", "amount": 1, "price": 1000000001}`,
	} {
		if w := callOn(t, r, http.MethodPost, "/item", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body, w.Code)
		}
	}
	w := callOn(t, r, http.MethodPost, "/item", `{"order_id": "G-2/KMA/26", "item_name": "A", "size": "", "amount": 3, "price": 1000, "sub_total": 999999}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("good item: %d %s", w.Code, w.Body.String())
	}
	var it dto.Items
	json.Unmarshal(w.Body.Bytes(), &it)
	if it.SubTotal != 3000 {
		t.Errorf("sub_total %d, want 3000 (quantity × price)", it.SubTotal)
	}
	// A PATCH sending only a sub_total can't change it either.
	w = callOn(t, r, http.MethodPatch, fmt.Sprintf("/item/%d", it.Id), `{"sub_total": 1}`)
	json.Unmarshal(w.Body.Bytes(), &it)
	if it.SubTotal != 3000 {
		t.Errorf("after sub_total patch: %d, want 3000", it.SubTotal)
	}
	if w := callOn(t, r, http.MethodPatch, fmt.Sprintf("/item/%d", it.Id), `{"amount": -1}`); w.Code != http.StatusBadRequest {
		t.Errorf("negative quantity patch: %d, want 400", w.Code)
	}
	w = callOn(t, r, http.MethodPatch, fmt.Sprintf("/item/%d", it.Id), `{"price": 2500}`)
	json.Unmarshal(w.Body.Bytes(), &it)
	if it.SubTotal != 7500 {
		t.Errorf("after price patch: %d, want 7500", it.SubTotal)
	}
	// An invoice's discount can't be negative.
	if w := callOn(t, r, http.MethodPost, "/invoice", `{"id": "G-INV/26", "order_id": "G-2/KMA/26", "type": "dp", "discount": -100, "status": "unpaid", "tanggal": "2026-12-01T00:00:00Z"}`); w.Code != http.StatusBadRequest {
		t.Errorf("negative discount: %d, want 400", w.Code)
	}
}

// Kas Bon and Bukti Kas lines refuse negative or absurd numbers.
func TestLineNumbers(t *testing.T) {
	r := guardRouter()
	sid := testSupplier(t)
	for _, body := range []string{
		`{"new_headers": [{"id": "G-KB1", "date": "2026-12-01"}], "production_create": [{"header_id": "G-KB1", "material_name": "X", "price": -1, "si_unit": "m", "amount": 1, "supplier_id": ` + sid + `}]}`,
		`{"new_headers": [{"id": "G-KB2", "date": "2026-12-01"}], "production_create": [{"header_id": "G-KB2", "material_name": "X", "price": 1000, "si_unit": "m", "amount": 0, "supplier_id": ` + sid + `}]}`,
		`{"new_headers": [{"id": "G-KB3", "date": "2026-12-01"}], "operation_create": [{"header_id": "G-KB3", "category": "X", "price": 100000000001}]}`,
	} {
		if w := callOn(t, r, http.MethodPost, "/finance/batch", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", body[:60], w.Code)
		}
	}
	if headerExists("G-KB1") || headerExists("G-KB3") {
		t.Error("a refused batch still created its Kas Bon")
	}
	if w := callOn(t, r, http.MethodPost, "/bukti-kas/batch", `{"new_headers": [{"id": "G-BK1", "date": "2026-12-01"}], "item_create": [{"header_id": "G-BK1", "description": "X", "price": -5}]}`); w.Code != http.StatusBadRequest {
		t.Errorf("negative Bukti Kas line: %d, want 400", w.Code)
	}
	// In range: saved.
	if w := callOn(t, r, http.MethodPost, "/finance/batch", `{"new_headers": [{"id": "G-KB4", "date": "2026-12-01"}], "production_create": [{"header_id": "G-KB4", "material_name": "X", "price": 38000, "si_unit": "m", "amount": 2.5, "supplier_id": `+sid+`}]}`); w.Code != http.StatusOK {
		t.Errorf("good batch: %d %s", w.Code, w.Body.String())
	}
}
