package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

// A DO or SJ's day can move, back or forward and more than once, with each
// change in its history and nothing else on it touched; it can't be emptied
// or saved with a half-typed year. Moving it doesn't mark the order delivered.
func TestDeliveryDayMoves(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/order", PostOrders)
	r.POST("/delivery", PostDelivery)
	r.PATCH("/delivery/*id", UpdateDelivery)
	get := func(id string) dto.Delivery {
		t.Helper()
		var d dto.Delivery
		if err := Connect().Where("id = ?", id).First(&d).Error; err != nil {
			t.Fatal(err)
		}
		return d
	}
	if w := callOn(t, r, http.MethodPost, "/order", `{"id": "974/KMA/92", "company": "A", "date": "2092-03-01T00:00:00Z", "items": [{"item_name": "KEMEJA", "size": "M", "amount": 10, "price": 50000}]}`); w.Code != http.StatusCreated {
		t.Fatalf("order: %d %s", w.Code, w.Body.String())
	}
	defer func() { historyNow = time.Now }()
	for n, doc := range []struct{ id, path, kind string }{
		{"974/KMA/DO/92", "/delivery/974%2FKMA%2FDO%2F92", "DO"},
		{"974/KMA/SJ/92", "/delivery/974%2FKMA%2FSJ%2F92", "SJ"},
	} {
		if w := callOn(t, r, http.MethodPost, "/delivery", `{"id": "`+doc.id+`", "type": "`+doc.kind+`", "company": "A", "address": "X", "date": "2092-04-01T00:00:00Z", "order_id": "974/KMA/92"}`); w.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", doc.id, w.Code, w.Body.String())
		}
		// Later, sooner, later again: each some time after the last, so each
		// is an entry of its own.
		for i, day := range []string{"2092-04-05", "2092-03-28", "2092-04-09"} {
			after := time.Duration(n*10+i+1) * time.Hour
			historyNow = func() time.Time { return time.Now().Add(after) }
			if w := callOn(t, r, http.MethodPatch, doc.path, `{"date": "`+day+`T00:00:00Z"}`); w.Code != http.StatusOK {
				t.Fatalf("%s to %s: %d %s", doc.id, day, w.Code, w.Body.String())
			}
			if d := get(doc.id); d.Date.UTC().Format("2006-01-02") != day || d.Address != "X" || d.OrderId == nil {
				t.Fatalf("%s to %s: %+v", doc.id, day, d)
			}
		}
		if n := count(t, &dto.ChangeLog{}, "record_id = ? AND changes LIKE ?", doc.id, `%"date"%`); n != 3 {
			t.Fatalf("%s: %d entries for its days, want 3", doc.id, n)
		}
		for _, bad := range []string{`null`, `"0026-12-30T00:00:00Z"`, `"2206-01-01T00:00:00Z"`} {
			if w := callOn(t, r, http.MethodPatch, doc.path, `{"date": `+bad+`, "address": "Y"}`); w.Code != http.StatusBadRequest {
				t.Fatalf("%s took %s: %d %s", doc.id, bad, w.Code, w.Body.String())
			}
		}
		if d := get(doc.id); d.Address != "X" || d.Date.UTC().Format("2006-01-02") != "2092-04-09" {
			t.Fatalf("a refused save changed %s: %+v", doc.id, d)
		}
	}
	if w := callOn(t, r, http.MethodPost, "/delivery", `{"id": "975/KMA/DO/92", "type": "DO", "address": "X", "date": "0026-04-01T00:00:00Z", "order_id": "974/KMA/92"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a new one took the year 26: %d %s", w.Code, w.Body.String())
	}
	var o dto.Orders
	if err := Connect().Where("id = ?", "974/KMA/92").First(&o).Error; err != nil || o.DeliveredAt != nil {
		t.Fatalf("moving the papers' day marked the order delivered: %+v %v", o.DeliveredAt, err)
	}
}
