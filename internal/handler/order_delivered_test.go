package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

// An order is delivered when staff say so: making its DO doesn't mark it, the
// mark can be moved to another day and taken off again, other edits leave it
// alone, a cancelled order refuses it, and each change is in the history.
func TestOrderDelivered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/order", PostOrders)
	r.PATCH("/order/*id", UpdateOrders)
	r.POST("/delivery", PostDelivery)
	order := func() dto.Orders {
		var o dto.Orders
		if err := Connect().Where("id = ?", "973/KMA/92").First(&o).Error; err != nil {
			t.Fatal(err)
		}
		return o
	}
	patch := func(body string, want int) {
		t.Helper()
		if w := callOn(t, r, http.MethodPatch, "/order/973%2FKMA%2F92", body); w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	day := time.Date(2092, 4, 2, 0, 0, 0, 0, time.UTC)

	if w := callOn(t, r, http.MethodPost, "/order", `{"id": "973/KMA/92", "company": "A", "date": "2092-03-01T00:00:00Z", "items": [{"item_name": "KEMEJA", "size": "M", "amount": 10, "price": 50000}]}`); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if w := callOn(t, r, http.MethodPost, "/delivery", `{"id": "973/KMA/DO/92", "type": "DO", "address": "X", "date": "2092-04-01T00:00:00Z", "order_id": "973/KMA/92"}`); w.Code != http.StatusCreated {
		t.Fatalf("delivery: %d %s", w.Code, w.Body.String())
	}
	if order().DeliveredAt != nil {
		t.Fatal("making a DO marked the order delivered")
	}
	patch(`{"delivered_at": "2092-04-02T00:00:00Z"}`, http.StatusOK)
	if o := order(); o.DeliveredAt == nil || !o.DeliveredAt.Equal(day) {
		t.Fatalf("not marked: %+v", o.DeliveredAt)
	}
	patch(`{"po_number": "PO-2"}`, http.StatusOK)
	if order().DeliveredAt == nil {
		t.Fatal("another edit took the mark off")
	}
	patch(`{"delivered_at": "2092-04-05T00:00:00Z"}`, http.StatusOK)
	if !order().DeliveredAt.Equal(day.AddDate(0, 0, 3)) {
		t.Fatal("the day wasn't changed")
	}
	entries := func() int64 {
		return count(t, &dto.ChangeLog{}, "record_id = ? AND changes LIKE ?", "973/KMA/92", `%"delivered_at"%`)
	}
	if n := entries(); n != 1 {
		t.Fatalf("history entries once marked: %d, want 1 (edits a moment apart read as one)", n)
	}
	// Taken off some time later: an entry of its own.
	historyNow = func() time.Time { return time.Now().Add(time.Hour) }
	defer func() { historyNow = time.Now }()
	patch(`{"delivered_at": null}`, http.StatusOK)
	if order().DeliveredAt != nil {
		t.Fatal("the mark wasn't taken off")
	}
	if n := entries(); n != 2 {
		t.Fatalf("history entries once taken off: %d, want 2", n)
	}

	// Cancelled: refused, saving nothing. Reactivating in the same save is fine.
	patch(`{"cancelled_at": "2092-04-06T00:00:00Z"}`, http.StatusOK)
	patch(`{"delivered_at": "2092-04-07T00:00:00Z", "po_number": "PO-3"}`, http.StatusConflict)
	if o := order(); o.DeliveredAt != nil || *o.PoNumber != "PO-2" {
		t.Fatalf("a refused save changed the order: %+v", o)
	}
	patch(`{"delivered_at": "2092-04-07T00:00:00Z", "cancelled_at": null}`, http.StatusOK)
	if order().DeliveredAt == nil {
		t.Fatal("reactivating and marking at once didn't mark it")
	}
	// Marking and cancelling at once is refused too; cancelling a delivered
	// order keeps when it was delivered.
	patch(`{"delivered_at": "2092-04-08T00:00:00Z", "cancelled_at": "2092-04-08T00:00:00Z"}`, http.StatusConflict)
	patch(`{"cancelled_at": "2092-04-08T00:00:00Z"}`, http.StatusOK)
	patch(`{"delivered_at": null}`, http.StatusOK)
}
