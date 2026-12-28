package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func quotationRouter() *gin.Engine {
	r := trashRouter()
	r.GET("/quotation", GetQuotations)
	r.GET("/quotation/*id", GetQuotationByID)
	r.POST("/quotation", PostQuotation)
	r.PATCH("/quotation/*id", UpdateQuotation)
	r.DELETE("/quotation/*id", DeleteQuotation)
	r.POST("/order", PostOrders)
	r.PATCH("/order/*id", UpdateOrders)
	return r
}

func quotationRow(t *testing.T, id string) dto.Quotation {
	t.Helper()
	var q dto.Quotation
	if err := withLines(Connect()).Where("id = ?", id).First(&q).Error; err != nil {
		t.Fatalf("quotation %s: %v", id, err)
	}
	return q
}

const quoteLines = `[{"item_name": " KEMEJA ", "size": "M", "amount": 10, "price": 50000}, {"item_name": "APRON", "amount": 2, "price": 30000}]`

// Saved with its lines, refused when a line or its number is wrong, changed
// as a whole, and never over a change someone else made meanwhile.
func TestQuotationSaving(t *testing.T) {
	r := quotationRouter()
	at := "/quotation/" + url.PathEscape("901/KMA/SPH/92")
	if w := callOn(t, r, http.MethodPost, "/quotation", `{"id": "901/KMA/SPH/92", "company": "A", "date": "2092-03-01T00:00:00Z", "order_id": "x", "items": `+quoteLines+`}`); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	q := quotationRow(t, "901/KMA/SPH/92")
	if len(q.Items) != 2 || q.Items[0].ItemName != "KEMEJA" || q.Items[1].Size != "" || q.OrderId != nil {
		t.Fatalf("saved as %+v", q)
	}
	for name, body := range map[string]string{
		"taken number": `{"id": "901/KMA/SPH/92", "company": "B", "date": "2092-03-01T00:00:00Z"}`,
		"no name":      `{"id": "902/KMA/SPH/92", "date": "2092-03-01T00:00:00Z", "items": [{"item_name": " ", "amount": 1, "price": 1}]}`,
		"no quantity":  `{"id": "902/KMA/SPH/92", "date": "2092-03-01T00:00:00Z", "items": [{"item_name": "A", "amount": 0, "price": 1}]}`,
		"bad number":   `{"id": "902%", "date": "2092-03-01T00:00:00Z"}`,
		"long notes":   `{"id": "902/KMA/SPH/92", "date": "2092-03-01T00:00:00Z", "notes": "` + strings.Repeat("a", 5001) + `"}`,
	} {
		if w := callOn(t, r, http.MethodPost, "/quotation", body); w.Code < 400 || w.Code >= 500 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if n := count(t, &dto.Quotation{}, "id LIKE ?", "902%"); n != 0 {
		t.Fatalf("%d refused quotations were saved", n)
	}

	// The version it was read at, as the browser sends it back.
	var read struct {
		UpdatedAt string `json:"updated_at"`
	}
	json.Unmarshal(callOn(t, r, http.MethodGet, at, "").Body.Bytes(), &read)
	w := callOn(t, r, http.MethodPatch, at, `{"updated_at": "`+read.UpdatedAt+`", "notes": "DP 50%", "items": [{"item_name": "TOPI", "amount": 5, "price": 20000}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	if q := quotationRow(t, "901/KMA/SPH/92"); len(q.Items) != 1 || q.Items[0].ItemName != "TOPI" || q.Notes == nil || q.Company != "A" {
		t.Fatalf("changed to %+v", q)
	}
	if w := callOn(t, r, http.MethodPatch, at, `{"updated_at": "`+read.UpdatedAt+`", "items": []}`); w.Code != http.StatusConflict {
		t.Fatalf("a save over someone else's: %d", w.Code)
	}
	// A field alone leaves the lines be; a new number takes them along.
	if w := callOn(t, r, http.MethodPatch, at, `{"id": "903/KMA/SPH/92", "declined_at": "2092-03-05T00:00:00Z"}`); w.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if q := quotationRow(t, "903/KMA/SPH/92"); len(q.Items) != 1 || q.DeclinedAt == nil {
		t.Fatalf("renamed to %+v", q)
	}
	if w := callOn(t, r, http.MethodGet, at, ""); w.Code != http.StatusNotFound {
		t.Fatalf("the old number: %d", w.Code)
	}
}

// A quotation becomes one order, once; it's locked while that order exists,
// follows its new number, is waiting again when it's deleted and linked
// again by Undo.
func TestQuotationBecomesOrder(t *testing.T) {
	r := quotationRouter()
	const id = "911/KMA/SPH/92"
	at := "/quotation/" + url.PathEscape(id)
	callOn(t, r, http.MethodPost, "/quotation", `{"id": "`+id+`", "company": "A", "date": "2092-03-01T00:00:00Z", "items": `+quoteLines+`}`)
	order := func(orderId string) int {
		return callOn(t, r, http.MethodPost, "/order", `{"id": "`+orderId+`", "company": "A", "date": "2092-03-02T00:00:00Z", "quotation_id": "`+id+`", "items": `+quoteLines+`}`).Code
	}
	if code := order("911/KMA/92"); code != http.StatusCreated {
		t.Fatalf("order from it: %d", code)
	}
	if q := quotationRow(t, id); q.OrderId == nil || *q.OrderId != "911/KMA/92" {
		t.Fatalf("not linked: %+v", q.OrderId)
	}
	if n := count(t, &dto.ChangeLog{}, "record_id = ? AND action = ? AND changes LIKE ?", "911/KMA/92", "created", "%"+id+"%"); n != 1 {
		t.Fatal("the order's history doesn't name its quotation")
	}
	if code := order("912/KMA/92"); code != http.StatusConflict || count(t, &dto.Orders{}, "id = ?", "912/KMA/92") != 0 {
		t.Fatalf("a second order from it: %d", code)
	}
	if w := callOn(t, r, http.MethodPatch, at, `{"company": "B"}`); w.Code != http.StatusConflict {
		t.Fatalf("changing it after: %d", w.Code)
	}
	if w := callOn(t, r, http.MethodPatch, "/order/"+url.PathEscape("911/KMA/92"), `{"id": "913/KMA/92"}`); w.Code != http.StatusOK {
		t.Fatalf("rename the order: %d", w.Code)
	}
	if q := quotationRow(t, id); q.OrderId == nil || *q.OrderId != "913/KMA/92" {
		t.Fatal("the link didn't follow the order's new number")
	}
	undo := deleteForRestore(t, r, "/order/"+url.PathEscape("913/KMA/92"))
	if q := quotationRow(t, id); q.OrderId != nil {
		t.Fatal("still linked to a deleted order")
	}
	restore(t, r, undo, http.StatusOK)
	if q := quotationRow(t, id); q.OrderId == nil || len(q.Items) != 2 {
		t.Fatal("Undo didn't link it back")
	}
	if code := callOn(t, r, http.MethodPost, "/order", `{"id": "914/KMA/92", "company": "A", "date": "2092-03-02T00:00:00Z", "quotation_id": "nope"}`).Code; code != http.StatusConflict {
		t.Fatalf("from a quotation that isn't there: %d", code)
	}
}

// Deleting one can be undone, lines and all; deleting its client leaves it,
// unlinked, and Undo links it again.
func TestQuotationUndo(t *testing.T) {
	r := quotationRouter()
	const id = "921/KMA/SPH/92"
	at := "/quotation/" + url.PathEscape(id)
	seed(t, &dto.Client{Id: 9210, ClientName: "QUOTED"})
	callOn(t, r, http.MethodPost, "/quotation", `{"id": "`+id+`", "client_id": 9210, "company": "QUOTED", "date": "2092-03-01T00:00:00Z", "items": `+quoteLines+`}`)

	undo := deleteForRestore(t, r, at)
	if n := count(t, &dto.QuotationItem{}, "quotation_id = ?", id); n != 0 {
		t.Fatalf("%d lines left behind", n)
	}
	restore(t, r, undo, http.StatusOK)
	if q := quotationRow(t, id); len(q.Items) != 2 || q.Items[0].ItemName != "KEMEJA" || q.ClientId == nil {
		t.Fatalf("came back as %+v", q)
	}
	undo = deleteForRestore(t, r, "/client/9210")
	if q := quotationRow(t, id); q.ClientId != nil || q.Company != "QUOTED" {
		t.Fatal("still linked to a deleted client")
	}
	restore(t, r, undo, http.StatusOK)
	if q := quotationRow(t, id); q.ClientId == nil || *q.ClientId != 9210 {
		t.Fatal("Undo didn't link the client back")
	}
}
