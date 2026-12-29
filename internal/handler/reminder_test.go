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

func reminderRouter() *gin.Engine {
	r := historyRouter()
	r.GET("/reminder", GetReminders)
	r.POST("/reminder", PostReminder)
	r.PATCH("/reminder/:id", UpdateReminder)
	r.DELETE("/reminder/:id", DeleteReminder)
	return r
}

func addReminder(t *testing.T, r *gin.Engine, body string) dto.Reminder {
	t.Helper()
	var got dto.Reminder
	json.Unmarshal(mustCall(t, r, http.MethodPost, "/reminder", body, http.StatusCreated).Body.Bytes(), &got)
	t.Cleanup(func() { Connect().Where("id = ?", got.Id).Delete(&dto.Reminder{}) })
	return got
}

func listReminders(t *testing.T, r *gin.Engine) []dto.Reminder {
	t.Helper()
	var got []dto.Reminder
	json.Unmarshal(mustCall(t, r, http.MethodGet, "/reminder", "", http.StatusOK).Body.Bytes(), &got)
	return got
}

// What's saved is the text, day and order sent; who wrote it and whether it's
// done aren't the request's to say.
func TestReminderAddAndRefuse(t *testing.T) {
	r := reminderRouter()
	got := addReminder(t, r, `{"id": 5, "text": "  Telepon hotel soal DP  ", "due": "2097-01-05", "created_by": "Bukan saya", "done_at": "2020-01-01T00:00:00Z", "done_by": "X"}`)
	if got.Text != "Telepon hotel soal DP" || got.Due == nil || *got.Due != "2097-01-05" || got.CreatedBy != "Andi" || got.DoneAt != nil || got.DoneBy != "" {
		t.Errorf("saved as %+v", got)
	}
	for _, body := range []string{
		`{}`, `{"text": "   "}`, `{"text": 5}`, `[]`, `{"text": "` + strings.Repeat("é", maxReminderText+1) + `"}`,
		`{"text": "A", "due": "besok"}`, `{"text": "A", "due": "2026-02-30"}`, `{"text": "A", "due": "2026-1-5"}`, `{"text": "A", "due": "9999-01-01"}`,
		`{"text": "A", "order_id": "TIDAK/ADA"}`,
	} {
		if w := callOn(t, r, http.MethodPost, "/reminder", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	addReminder(t, r, `{"text": "`+strings.Repeat("é", maxReminderText)+`", "due": "", "order_id": ""}`)
}

// Soonest first, no day last, then the ones ticked off; long-done ones aren't
// listed, but are still there.
func TestReminderOrder(t *testing.T) {
	r := reminderRouter()
	ids := map[string]uint64{}
	for _, x := range [][2]string{{"none", "null"}, {"later", `"2097-03-01"`}, {"soon", `"2097-02-01"`}, {"done", `"2097-01-01"`}, {"old", `"2097-01-01"`}} {
		ids[x[0]] = addReminder(t, r, fmt.Sprintf(`{"text": %q, "due": %s}`, x[0], x[1])).Id
	}
	for _, x := range []string{"done", "old"} {
		mustCall(t, r, http.MethodPatch, fmt.Sprintf("/reminder/%d", ids[x]), `{"done": true}`, http.StatusOK)
	}
	Connect().Model(&dto.Reminder{}).Where("id = ?", ids["old"]).Update("done_at", time.Now().UTC().Add(-reminderShownFor-time.Hour))
	var order []string
	for _, x := range listReminders(t, r) {
		if ids[x.Text] == x.Id {
			order = append(order, x.Text)
		}
	}
	if got := strings.Join(order, " "); got != "soon later none done" {
		t.Errorf("listed as %q", got)
	}
	if count(t, &dto.Reminder{}, "id = ?", ids["old"]) != 1 {
		t.Error("an old one was removed")
	}
}

// Each save changes only what it sends, and a second tick doesn't take the
// credit from the first.
func TestReminderChange(t *testing.T) {
	r := reminderRouter()
	one := addReminder(t, r, `{"text": "Kirim contoh", "due": "2097-02-01"}`)
	path := fmt.Sprintf("/reminder/%d", one.Id)
	patch := func(who, body string, want int) dto.Reminder {
		t.Helper()
		w := callAs(t, r, who, http.MethodPatch, path, body)
		if w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
		var got dto.Reminder
		json.Unmarshal(w.Body.Bytes(), &got)
		return got
	}
	if got := patch("Budi", `{"done": true}`, 200); got.DoneAt == nil || got.DoneBy != "Budi" || got.Text != "Kirim contoh" || got.Due == nil {
		t.Errorf("ticked: %+v", got)
	}
	if got := patch("Citra", `{"done": true}`, 200); got.DoneBy != "Budi" {
		t.Errorf("ticked twice: %+v", got)
	}
	if got := patch("Citra", `{"text": "Kirim 2 contoh"}`, 200); got.DoneBy != "Budi" || got.Text != "Kirim 2 contoh" || got.CreatedBy != "Andi" {
		t.Errorf("renamed: %+v", got)
	}
	if got := patch("Citra", `{"done": false, "due": null}`, 200); got.DoneAt != nil || got.DoneBy != "" || got.Due != nil {
		t.Errorf("put back: %+v", got)
	}
	patch("", `{"text": " "}`, 400)
	patch("", `{"due": "x"}`, 400)
	patch("", `{"order_id": "TIDAK/ADA"}`, 400)
	var now dto.Reminder
	Connect().Where("id = ?", one.Id).First(&now)
	if now.Text != "Kirim 2 contoh" || now.Due != nil || now.OrderId != nil {
		t.Errorf("a refused save changed it: %+v", now)
	}
	mustCall(t, r, http.MethodPatch, "/reminder/999999999", `{"done": true}`, http.StatusNotFound)
	mustCall(t, r, http.MethodPatch, "/reminder/x", `{"done": true}`, http.StatusBadRequest)
	mustCall(t, r, http.MethodDelete, "/reminder/999999999", "", http.StatusNotFound)
	id := deleteForRestore(t, r, path)
	mustCall(t, r, http.MethodPatch, path, `{"done": true}`, http.StatusNotFound)
	restore(t, r, id, http.StatusOK)
	restore(t, r, id, http.StatusNotFound)
	Connect().Where("id = ?", one.Id).First(&now)
	if now.Text != "Kirim 2 contoh" || now.CreatedBy != "Andi" {
		t.Errorf("back as %+v", now)
	}
}

// A reminder follows its order's number, stays without it when the order is
// deleted, and is linked again by that delete's Undo.
func TestReminderAndItsOrder(t *testing.T) {
	r := reminderRouter()
	seed(t, &dto.Orders{Id: "970/KMA/97", Date: time.Date(2097, 1, 1, 0, 0, 0, 0, time.UTC)})
	one := addReminder(t, r, `{"text": "Cek kain", "order_id": "970/KMA/97"}`)
	orderOf := func() string {
		var now dto.Reminder
		if err := Connect().Where("id = ?", one.Id).First(&now).Error; err != nil {
			t.Fatal(err)
		}
		if now.OrderId == nil {
			return ""
		}
		return *now.OrderId
	}
	mustCall(t, r, http.MethodPatch, "/order/970/KMA/97", `{"id": "971/KMA/97"}`, http.StatusOK)
	if got := orderOf(); got != "971/KMA/97" {
		t.Errorf("after the rename: %q", got)
	}
	id := deleteForRestore(t, r, "/order/971/KMA/97")
	if got := orderOf(); got != "" {
		t.Errorf("after the delete: %q", got)
	}
	restore(t, r, id, http.StatusOK)
	if got := orderOf(); got != "971/KMA/97" {
		t.Errorf("after the undo: %q", got)
	}
	// Deleted itself, then its order: it comes back on its own.
	id = deleteForRestore(t, r, fmt.Sprintf("/reminder/%d", one.Id))
	deleteForRestore(t, r, "/order/971/KMA/97")
	restore(t, r, id, http.StatusOK)
	if got := orderOf(); got != "" {
		t.Errorf("back on a deleted order: %q", got)
	}
}
