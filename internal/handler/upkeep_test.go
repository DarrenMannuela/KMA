package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func deliveryLineRouter() *gin.Engine {
	r := trashRouter()
	r.POST("/delivery-item", PostDeliveryItem)
	r.PATCH("/delivery-item/:id", UpdateDeliveryItem)
	r.DELETE("/delivery-item/:id", DeleteDeliveryItem)
	return r
}

// A delivery line keeps its quantity in range, can't point at a delivery
// that isn't there (400, not a 500), isn't added to a cancelled order's
// delivery, and its delete can be undone.
func TestDeliveryLines(t *testing.T) {
	r := deliveryLineRouter()
	date := time.Date(2097, 3, 1, 0, 0, 0, 0, time.UTC)
	open, cancelled := "980/KMA/97", "981/KMA/97"
	seed(t, &dto.Orders{Id: open, Date: date}, &dto.Orders{Id: cancelled, Date: date, CancelledAt: &date})
	seed(t, &dto.Delivery{Id: "980/DO/97", Type: "do", Date: date, OrderId: &open},
		&dto.Delivery{Id: "981/DO/97", Type: "do", Date: date, OrderId: &cancelled})

	for _, amount := range []int{0, -5, 1_000_001} {
		body := fmt.Sprintf(`{"delivery_id": "980/DO/97", "item_name": "KAOS", "amount": %d}`, amount)
		if w := callOn(t, r, http.MethodPost, "/delivery-item", body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), badQtyMsg) {
			t.Errorf("amount %d: %d %s", amount, w.Code, w.Body.String())
		}
	}
	if w := callOn(t, r, http.MethodPost, "/delivery-item", `{"delivery_id": "NOPE/DO", "item_name": "KAOS", "amount": 1}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), missingLinkMsg) {
		t.Errorf("missing delivery: %d %s", w.Code, w.Body.String())
	}
	if w := callOn(t, r, http.MethodPost, "/delivery-item", `{"delivery_id": "981/DO/97", "item_name": "KAOS", "amount": 1}`); w.Code != http.StatusConflict {
		t.Errorf("line on a cancelled order's delivery: %d %s", w.Code, w.Body.String())
	}

	w := callOn(t, r, http.MethodPost, "/delivery-item", `{"delivery_id": "980/DO/97", "item_name": "KAOS", "size": "L", "amount": 12, "box_number": 2}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("good line: %d %s", w.Code, w.Body.String())
	}
	var line dto.DeliveryItem
	json.Unmarshal(w.Body.Bytes(), &line)
	path := fmt.Sprintf("/delivery-item/%d", line.Id)

	if w := callOn(t, r, http.MethodPatch, path, `{"amount": -1}`); w.Code != http.StatusBadRequest {
		t.Errorf("negative quantity patch: %d", w.Code)
	}
	if w := callOn(t, r, http.MethodPatch, path, `{"delivery_id": "981/DO/97"}`); w.Code != http.StatusConflict {
		t.Errorf("move to a cancelled order's delivery: %d", w.Code)
	}
	if w := callOn(t, r, http.MethodPatch, path, `{"amount": 10}`); w.Code != http.StatusOK {
		t.Errorf("good patch: %d %s", w.Code, w.Body.String())
	}

	// Delete and undo: the same line comes back, box and size included.
	id := deleteForRestore(t, r, path)
	if count(t, &dto.DeliveryItem{}, "id = ?", line.Id) != 0 {
		t.Fatal("line still there after delete")
	}
	restore(t, r, id, http.StatusOK)
	var back dto.DeliveryItem
	if err := Connect().Where("id = ?", line.Id).First(&back).Error; err != nil {
		t.Fatalf("line not restored: %v", err)
	}
	if back.Amount != 10 || back.Size == nil || *back.Size != "L" || back.BoxNumber == nil || *back.BoxNumber != 2 {
		t.Errorf("restored line differs: %+v", back)
	}
	restore(t, r, id, http.StatusNotFound) // only once

	// A line whose delivery was deleted since can't come back on its own.
	id = deleteForRestore(t, r, path)
	deleteForRestore(t, r, "/delivery/980%2FDO%2F97")
	if w := callOn(t, r, http.MethodPost, "/trash/"+id+"/restore", ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Delivery 980/DO/97 no longer exists") {
		t.Errorf("restore without its delivery: %d %s", w.Code, w.Body.String())
	}

	if w := callOn(t, r, http.MethodDelete, "/delivery-item/999999", ""); w.Code != http.StatusNotFound || w.Header().Get(restoreHeader) != "" {
		t.Errorf("missing line: %d, header %q", w.Code, w.Header().Get(restoreHeader))
	}
}

// A supplier on Kas Bon lines isn't deleted, and the answer says why (it
// was a bare 500 "database error"); one without lines still is.
func TestSupplierOnKasBonLines(t *testing.T) {
	r := trashRouter()
	used := dto.Supplier{SupplierName: "USED SUPPLIER", SupplierCategory: "general_supplier"}
	unused := dto.Supplier{SupplierName: "UNUSED SUPPLIER", SupplierCategory: "general_supplier"}
	seed(t, &used, &unused)
	seed(t, &dto.FinanceHeader{Id: "01/KB/97", Date: "2097-01-02"})
	seed(t, &dto.ProductionItem{HeaderId: "01/KB/97", MaterialName: "DRILL", Price: 1000, SiUnit: "m", Amount: 1, SupplierId: int(used.Id)})

	w := callOn(t, r, http.MethodDelete, fmt.Sprintf("/supplier/%d", used.Id), "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Kas Bon lines") {
		t.Errorf("supplier in use: %d %s", w.Code, w.Body.String())
	}
	if count(t, &dto.Supplier{}, "id = ?", used.Id) != 1 {
		t.Error("supplier in use was deleted")
	}
	deleteForRestore(t, r, fmt.Sprintf("/supplier/%d", unused.Id))
}

// A line or contact saved under something that was just deleted answers 400
// "refresh", not 500.
func TestMissingLinkIsNotAServerError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/production-item", PostProductionItem)
	r.POST("/operation-item", PostOperationItem)
	r.POST("/client-contact", PostClientContact)
	sid := testSupplier(t)
	for path, body := range map[string]string{
		"/production-item": `{"header_id": "GONE/KB", "material_name": "X", "price": 1, "si_unit": "m", "amount": 1, "supplier_id": ` + sid + `}`,
		"/operation-item":  `{"header_id": "GONE/KB", "category": "X", "price": 1}`,
		"/client-contact":  `{"client_id": 999999, "name": "X"}`,
	} {
		if w := callOn(t, r, http.MethodPost, path, body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), missingLinkMsg) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

// The server is built with an SQLite that has the WAL-reset fix (3.51.3+),
// deliveries are indexed by contact, and PRAGMA optimize runs.
func TestDatabaseUpkeep(t *testing.T) {
	var major, minor, patch int
	if _, err := fmt.Sscanf(SQLiteVersion(), "%d.%d.%d", &major, &minor, &patch); err != nil {
		t.Fatalf("version %q: %v", SQLiteVersion(), err)
	}
	if major*1_000_000+minor*1_000+patch < 3_051_003 {
		t.Errorf("SQLite %s predates the WAL-reset fix (3.51.3)", SQLiteVersion())
	}
	var n int64
	Connect().Raw("SELECT count(*) FROM pragma_index_list('deliveries') il JOIN pragma_index_info(il.name) ii WHERE ii.name = 'client_contact_id'").Scan(&n)
	if n == 0 {
		t.Error("deliveries.client_contact_id has no index")
	}
	Optimize(true)
	Optimize(false)
}
