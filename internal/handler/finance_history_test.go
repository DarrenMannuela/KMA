package handler

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
)

func financeHistoryRouter() *gin.Engine {
	r := historyRouter()
	r.POST("/finance/batch", PostFinanceBatch)
	r.POST("/recurring-cost", PostRecurringCost)
	r.POST("/recurring-cost/post-month", PostRecurringMonth)
	return r
}

// acts lists a record's entries oldest first: "Rina created", "Andi line_changed KAIN".
func acts(t *testing.T, r *gin.Engine, kind, id string) []string {
	t.Helper()
	list := historyOf(t, r, kind, id)
	out := make([]string, len(list))
	for i, e := range list {
		out[len(list)-1-i] = strings.TrimSpace(e.UserName + " " + e.Action + " " + e.Subject)
	}
	return out
}

func wantActs(t *testing.T, r *gin.Engine, kind, id string, want ...string) {
	t.Helper()
	if got := acts(t, r, kind, id); strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Fatalf("history of %s %s:\n got %q\nwant %q", kind, id, got, want)
	}
}

func postAs(t *testing.T, r *gin.Engine, who, path, body string, want int) {
	t.Helper()
	if w := callAs(t, r, who, http.MethodPost, path, body); w.Code != want {
		t.Fatalf("%s by %s: %d %s", path, who, w.Code, w.Body.String())
	}
}

func productionOf(t *testing.T, header string) []dto.ProductionItem {
	t.Helper()
	var rows []dto.ProductionItem
	if err := Connect().Where("header_id = ?", header).Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestKasBonHistorySaysWhoEnteredAndChangedIt(t *testing.T) {
	r := financeHistoryRouter()
	sup := testSupplier(t)
	line := func(kb, name string, price int) string {
		return fmt.Sprintf(`{"header_id":%q,"material_name":%q,"price":%d,"si_unit":"meter","amount":2.5,"supplier_id":%s}`, kb, name, price, sup)
	}
	// A new one is one entry, by the person who made it, however many lines.
	postAs(t, r, "Rina", "/finance/batch", `{"new_headers":[{"id":"H1/KB/26","date":"2026-12-01","description":"KAIN"}],"production_create":[`+line("H1/KB/26", "KAIN", 10000)+`,`+line("H1/KB/26", "KAIN", 15000)+`]}`, 200)
	wantActs(t, r, "kas_bon", "H1/KB/26", "Rina created")

	rows := productionOf(t, "H1/KB/26")
	// Two lines with one name, changed one after the other: two entries,
	// each with its own figures.
	postAs(t, r, "Budi", "/finance/batch", fmt.Sprintf(`{"production_update":[{"id":%d,"fields":{"price":20000}}]}`, rows[0].Id), 200)
	postAs(t, r, "Budi", "/finance/batch", fmt.Sprintf(`{"production_update":[{"id":%d,"fields":{"price":25000}}]}`, rows[1].Id), 200)
	wantActs(t, r, "kas_bon", "H1/KB/26", "Rina created", "Budi line_changed KAIN", "Budi line_changed KAIN")
	if e := historyOf(t, r, "kas_bon", "H1/KB/26")[0]; string(e.Changes) != `[{"field":"price","from":15000,"to":25000}]` {
		t.Fatalf("second line's change: %s", e.Changes)
	}
	// The same line again a moment later carries on from its entry.
	postAs(t, r, "Budi", "/finance/batch", fmt.Sprintf(`{"production_update":[{"id":%d,"fields":{"price":26000}}]}`, rows[1].Id), 200)
	if e := historyOf(t, r, "kas_bon", "H1/KB/26"); len(e) != 3 || string(e[0].Changes) != `[{"field":"price","from":15000,"to":26000}]` {
		t.Fatalf("carried on: %d entries, %s", len(e), e[0].Changes)
	}
	// A line added and one removed, the supplier by name.
	postAs(t, r, "Andi", "/finance/batch", `{"production_create":[`+line("H1/KB/26", "BENANG", 5000)+`]}`, 200)
	added := historyOf(t, r, "kas_bon", "H1/KB/26")[0]
	if added.Action != "line_added" || added.Subject != "BENANG" || strings.Contains(string(added.Changes), "supplier_id") || !strings.Contains(string(added.Changes), `"field":"supplier"`) {
		t.Fatalf("added: %s %s %s", added.Action, added.Subject, added.Changes)
	}
	postAs(t, r, "Andi", "/finance/batch", fmt.Sprintf(`{"production_delete":[%d]}`, rows[0].Id), 200)
	wantActs(t, r, "kas_bon", "H1/KB/26", "Rina created", "Budi line_changed KAIN", "Budi line_changed KAIN", "Andi line_added BENANG", "Andi line_removed KAIN")
	// Its date.
	postAs(t, r, "Andi", "/finance/batch", `{"header_update":[{"id":"H1/KB/26","date":"2026-12-02"}]}`, 200)
	if e := historyOf(t, r, "kas_bon", "H1/KB/26")[0]; e.Action != "updated" || string(e.Changes) != `[{"field":"date","from":"2026-12-01","to":"2026-12-02"}]` {
		t.Fatalf("date: %s %s", e.Action, e.Changes)
	}
}

func TestKasBonHistoryOfMovesBulkAndDelete(t *testing.T) {
	r := financeHistoryRouter()
	var lines []string
	for i := 0; i < maxLinesListed+1; i++ {
		lines = append(lines, fmt.Sprintf(`{"header_id":"H2/KB/26","category":"MAKAN","description":"MAKAN %d","price":1000}`, i))
	}
	postAs(t, r, "Rina", "/finance/batch", `{"new_headers":[{"id":"H2/KB/26","date":"2026-12-01","description":"MAKAN"},{"id":"H3/KB/26","date":"2026-12-01","description":"LAIN"}],"operation_create":[{"header_id":"H2/KB/26","category":"MAKAN","description":"AWAL","price":7000},{"header_id":"H3/KB/26","category":"MAKAN","description":"LAIN","price":1000}]}`, 200)
	// A pasted sheet is one entry with its number.
	postAs(t, r, "Rina", "/finance/batch", `{"operation_create":[`+strings.Join(lines, ",")+`]}`, 200)
	wantActs(t, r, "kas_bon", "H2/KB/26", "Rina created", fmt.Sprintf("Rina lines_added %d", maxLinesListed+1))
	// Moved to another Kas Bon: removed from one, added to the other.
	var first dto.OperationItem
	Connect().Where("header_id = ? AND description = ?", "H2/KB/26", "AWAL").First(&first)
	postAs(t, r, "Budi", "/finance/batch", fmt.Sprintf(`{"operation_update":[{"id":%d,"fields":{"header_id":"H3/KB/26"}}]}`, first.Id), 200)
	wantActs(t, r, "kas_bon", "H3/KB/26", "Rina created", "Budi line_added AWAL")
	if a := acts(t, r, "kas_bon", "H2/KB/26"); a[len(a)-1] != "Budi line_removed AWAL" {
		t.Fatalf("moved away: %q", a)
	}
	// Its last lines deleted, it goes with them: one entry, with its total.
	var ids []string
	var rest []dto.OperationItem
	Connect().Where("header_id = ?", "H3/KB/26").Find(&rest)
	for _, l := range rest {
		ids = append(ids, itoa(l.Id))
	}
	postAs(t, r, "Andi", "/finance/batch", `{"operation_delete":[`+strings.Join(ids, ",")+`]}`, 200)
	wantActs(t, r, "kas_bon", "H3/KB/26", "Rina created", "Budi line_added AWAL", "Andi deleted")
	if e := historyOf(t, r, "kas_bon", "H3/KB/26")[0]; !strings.Contains(string(e.Changes), `{"field":"total","from":8000,"to":null}`) {
		t.Fatalf("deleted: %s", e.Changes)
	}
}

func TestARefusedKasBonLeavesNoHistory(t *testing.T) {
	r := financeHistoryRouter()
	postAs(t, r, "Rina", "/finance/batch", `{"new_headers":[{"id":"H4/KB/26","date":"2026-12-01","description":"X"}],"operation_create":[{"header_id":"H4/KB/26","category":"MAKAN","description":"X","price":1000,"order_id":"TIDAK-ADA"}]}`, 400)
	wantActs(t, r, "kas_bon", "H4/KB/26")
}

func TestRecurringMonthSaysWhoPostedIt(t *testing.T) {
	r := financeHistoryRouter()
	postAs(t, r, "Rina", "/recurring-cost", `{"category":"LISTRIK","description":"LISTRIK H5","price":500000,"active":true}`, 201)
	// The other tests share the database, and post every active cost.
	t.Cleanup(func() { Connect().Where("description = ?", "LISTRIK H5").Delete(&dto.RecurringCost{}) })
	postAs(t, r, "Dewi", "/recurring-cost/post-month", `{"month":"2031-01","header_id":"H5/KB/31","date":"2031-01-05"}`, 200)
	wantActs(t, r, "kas_bon", "H5/KB/31", "Dewi created")
}

func TestBuktiKasHistorySaysWhoEnteredIt(t *testing.T) {
	r := financeHistoryRouter()
	postAs(t, r, "Rina", "/bukti-kas/batch", `{"new_headers":[{"id":"H1/BK/26","date":"2026-12-01","description":"DP"}],"item_create":[{"header_id":"H1/BK/26","description":"DP KAOS","price":1000000}]}`, 200)
	var l dto.BuktiKasItem
	Connect().Where("header_id = ?", "H1/BK/26").First(&l)
	postAs(t, r, "Budi", "/bukti-kas/batch", fmt.Sprintf(`{"item_update":[{"id":%d,"fields":{"price":1500000,"description":"DP KAOS POLO"}}]}`, l.Id), 200)
	wantActs(t, r, "bukti_kas", "H1/BK/26", "Rina created", "Budi line_changed DP KAOS POLO")
	if e := historyOf(t, r, "bukti_kas", "H1/BK/26")[0]; string(e.Changes) != `[{"field":"description","from":"DP KAOS","to":"DP KAOS POLO"},{"field":"money","from":1000000,"to":1500000}]` {
		t.Fatalf("changed: %s", e.Changes)
	}
	postAs(t, r, "Budi", "/bukti-kas/batch", fmt.Sprintf(`{"item_delete":[%d]}`, l.Id), 200)
	wantActs(t, r, "bukti_kas", "H1/BK/26", "Rina created", "Budi line_changed DP KAOS POLO", "Budi deleted")
}

// The biggest batch allowed still saves quickly with its history.
func TestBiggestBatchWithHistory(t *testing.T) {
	r := financeHistoryRouter()
	var lines, edits []string
	for i := 0; i < 900; i++ {
		lines = append(lines, `{"header_id":"H6/KB/26","category":"MAKAN","description":"SAMA","price":1000}`)
	}
	postAs(t, r, "Rina", "/finance/batch", `{"new_headers":[{"id":"H6/KB/26","date":"2026-12-01","description":"X"}],"operation_create":[`+strings.Join(lines, ",")+`]}`, 200)
	var rows []dto.OperationItem
	Connect().Where("header_id = ?", "H6/KB/26").Find(&rows)
	for _, l := range rows {
		edits = append(edits, fmt.Sprintf(`{"id":%d,"fields":{"price":2000}}`, l.Id))
	}
	postAs(t, r, "Budi", "/finance/batch", `{"operation_update":[`+strings.Join(edits, ",")+`]}`, 200)
	var n int64
	Connect().Model(&dto.ChangeLog{}).Where("record_id = ? AND action = ?", "H6/KB/26", "line_changed").Count(&n)
	if n != 900 {
		t.Fatalf("%d entries for 900 changed lines", n)
	}
}
