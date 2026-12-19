package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func resetPresence(t *testing.T) *time.Time {
	t.Helper()
	presence.Lock()
	presence.m = map[presenceKey]*presenceEntry{}
	presence.Unlock()
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	presenceNow = func() time.Time { return now }
	t.Cleanup(func() { presenceNow = time.Now })
	return &now
}

// postPresence calls the handler as a signed-in user, the way RequireAuth
// leaves the context.
func postPresence(t *testing.T, uid uint, name string, body map[string]any) (int, []presenceEntry) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/presence", func(c *gin.Context) {
		c.Set("user_id", uid)
		c.Set("user_name", name)
		c.Set("user_email", "someone@example.test")
		PostPresence(c)
	})
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/presence", bytes.NewReader(b)))
	var out struct {
		Others []presenceEntry `json:"others"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.Others
}

func TestPresenceShowsWhoIsWhere(t *testing.T) {
	now := resetPresence(t)
	postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1", "kind": "invoice", "id": "001/KMA/26"})
	*now = now.Add(5 * time.Second)
	postPresence(t, 2, "Sari", map[string]any{"tab": "tab-sari-1", "kind": "invoice", "id": "001/KMA/26", "editing": true})

	// Budi sees Sari editing the same invoice, and never himself.
	code, others := postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1", "kind": "invoice", "id": "001/KMA/26"})
	if code != http.StatusOK || len(others) != 1 || others[0].Name != "Sari" || !others[0].Editing || others[0].ID != "001/KMA/26" {
		t.Fatalf("Budi sees %d %+v, want Sari editing 001/KMA/26", code, others)
	}

	// Someone on no record (a list page) still sees both.
	_, others = postPresence(t, 3, "Andi", map[string]any{"tab": "tab-andi-1"})
	if len(others) != 2 {
		t.Fatalf("Andi sees %+v, want Budi and Sari", others)
	}

	// Sari moves to a delivery: she's no longer on the invoice.
	postPresence(t, 2, "Sari", map[string]any{"tab": "tab-sari-1", "kind": "delivery", "id": "01/KMA/DO/26"})
	_, others = postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1", "kind": "invoice", "id": "001/KMA/26"})
	if len(others) != 1 || others[0].Kind != "delivery" || others[0].Editing {
		t.Fatalf("after Sari moved: %+v", others)
	}

	// Leaving (no kind) removes the tab at once.
	postPresence(t, 2, "Sari", map[string]any{"tab": "tab-sari-1"})
	_, others = postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1", "kind": "invoice", "id": "001/KMA/26"})
	if len(others) != 0 {
		t.Fatalf("after Sari left: %+v", others)
	}
}

func TestPresenceExpiresAndMergesTabs(t *testing.T) {
	now := resetPresence(t)
	postPresence(t, 2, "Sari", map[string]any{"tab": "tab-sari-1", "kind": "order", "id": "001/KMA/26"})
	*now = now.Add(10 * time.Second)
	postPresence(t, 2, "Sari", map[string]any{"tab": "tab-sari-2", "kind": "order", "id": "001/KMA/26", "editing": true})

	// Two tabs on one record show as one entry, editing, since the first.
	_, others := postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1"})
	if len(others) != 1 || !others[0].Editing || !others[0].Since.Equal(now.Add(-10*time.Second)) {
		t.Fatalf("merged: %+v", others)
	}

	// A tab that stops reporting is gone after the TTL; the other stays.
	*now = now.Add(presenceTTL - 5*time.Second)
	postPresence(t, 2, "Sari", map[string]any{"tab": "tab-sari-2", "kind": "order", "id": "001/KMA/26"})
	*now = now.Add(10 * time.Second)
	_, others = postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1"})
	if len(others) != 1 || others[0].Editing {
		t.Fatalf("after tab 1 expired: %+v", others)
	}
	*now = now.Add(presenceTTL + time.Second)
	_, others = postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1"})
	if len(others) != 0 {
		t.Fatalf("after both expired: %+v", others)
	}
}

func TestPresenceRefusesBadReports(t *testing.T) {
	resetPresence(t)
	for _, body := range []map[string]any{
		{"kind": "invoice", "id": "001/KMA/26"},               // no tab
		{"tab": "short", "kind": "invoice", "id": "x"},        // tab too short
		{"tab": "tab-<script>", "kind": "invoice", "id": "x"}, // not a tab id
		{"tab": "tab-budi-1", "kind": "client", "id": "4"},    // not a tracked kind
		{"tab": "tab-budi-1", "kind": "invoice", "id": "   "}, // no record
	} {
		if code, _ := postPresence(t, 1, "Budi", body); code != http.StatusBadRequest {
			t.Errorf("%v: status %d, want 400", body, code)
		}
	}
	// A person can't fill the list with made-up tabs: the oldest go.
	now := presenceNow()
	for i := 0; i < presenceTabsPerUser+15; i++ {
		presenceNow = func() time.Time { return now.Add(time.Duration(i) * time.Millisecond) }
		postPresence(t, 9, "Spam", map[string]any{"tab": "tab-spam-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), "kind": "invoice", "id": "001/KMA/26"})
	}
	presence.Lock()
	n := 0
	for k := range presence.m {
		if k.user == 9 {
			n++
		}
	}
	presence.Unlock()
	if n > presenceTabsPerUser {
		t.Errorf("one person holds %d tabs, want at most %d", n, presenceTabsPerUser)
	}
}

// The name falls back to the email's first part when the account has none.
func TestPresenceNameFallsBackToEmail(t *testing.T) {
	resetPresence(t)
	postPresence(t, 2, "", map[string]any{"tab": "tab-noname-1", "kind": "invoice", "id": "001/KMA/26"})
	_, others := postPresence(t, 1, "Budi", map[string]any{"tab": "tab-budi-1"})
	if len(others) != 1 || others[0].Name != "someone" {
		t.Fatalf("got %+v, want the name someone", others)
	}
}
