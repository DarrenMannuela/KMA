package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

// A deadline is saved with a new order, changed and taken off again by a
// PATCH, left alone by a PATCH that doesn't mention it, and each change is
// in the order's history.
func TestOrderDeadline(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/order", PostOrders)
	r.PATCH("/order/*id", UpdateOrders)
	order := func() dto.Orders {
		var o dto.Orders
		if err := Connect().Where("id = ?", "970/KMA/92").First(&o).Error; err != nil {
			t.Fatal(err)
		}
		return o
	}
	day := time.Date(2092, 3, 20, 0, 0, 0, 0, time.UTC)

	if w := callOn(t, r, http.MethodPost, "/order", `{"id": "970/KMA/92", "company": "A", "date": "2092-03-01T00:00:00Z", "deadline": "2092-03-20T00:00:00Z"}`); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if o := order(); o.Deadline == nil || !o.Deadline.Equal(day) {
		t.Fatalf("deadline not saved: %+v", o.Deadline)
	}
	if w := callOn(t, r, http.MethodPatch, "/order/970%2FKMA%2F92", `{"po_number": "PO-1"}`); w.Code != http.StatusOK || order().Deadline == nil {
		t.Fatalf("another edit dropped the deadline: %d", w.Code)
	}
	if w := callOn(t, r, http.MethodPatch, "/order/970%2FKMA%2F92", `{"deadline": "2092-03-25T00:00:00Z"}`); w.Code != http.StatusOK || !order().Deadline.Equal(day.AddDate(0, 0, 5)) {
		t.Fatalf("deadline not moved: %d %s", w.Code, w.Body.String())
	}
	if w := callOn(t, r, http.MethodPatch, "/order/970%2FKMA%2F92", `{"deadline": null}`); w.Code != http.StatusOK || order().Deadline != nil {
		t.Fatalf("deadline not taken off: %d %s", w.Code, w.Body.String())
	}
	if n := count(t, &dto.ChangeLog{}, "record_id = ? AND changes LIKE ?", "970/KMA/92", `%"deadline"%`); n == 0 {
		t.Fatal("the history doesn't mention the deadline")
	}
}

// A repeat order arrives with its items: saved together, sub_totals worked
// out by the server, the same line sent twice joined, and nothing saved at
// all when one line is wrong.
func TestNewOrderWithItems(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/order", PostOrders)

	body := `{"id": "971/KMA/92", "company": "A", "date": "2092-03-01T00:00:00Z", "items": [
		{"item_name": "KEMEJA", "size": "M", "amount": 10, "price": 50000, "sub_total": 1},
		{"item_name": "KEMEJA", "size": "M", "amount": 5, "price": 50000},
		{"item_name": "APRON", "size": null, "amount": 2, "price": 30000}]}`
	if w := callOn(t, r, http.MethodPost, "/order", body); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var items []dto.Items
	if err := Connect().Where("order_id = ?", "971/KMA/92").Order("id").Find(&items).Error; err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Amount != 15 || items[0].SubTotal != 750000 || items[1].SubTotal != 60000 || items[1].Size == nil {
		t.Fatalf("items: %+v", items)
	}

	for name, bad := range map[string]string{
		"no quantity": `{"item_name": "KEMEJA", "size": "M", "amount": 0, "price": 1}`,
		"no name":     `{"item_name": " ", "size": "M", "amount": 1, "price": 1}`,
	} {
		w := callOn(t, r, http.MethodPost, "/order", `{"id": "972/KMA/92", "company": "A", "date": "2092-03-01T00:00:00Z", "items": [`+bad+`]}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if n := count(t, &dto.Orders{}, "id = ?", "972/KMA/92"); n != 0 {
			t.Fatalf("%s: the order was saved anyway", name)
		}
	}
}
