package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// captureClientErrors resets the per-person limit, pins the clock and
// collects what would have been logged.
func captureClientErrors(t *testing.T) (*time.Time, *[]string) {
	t.Helper()
	clientErrorLimit.Lock()
	clientErrorLimit.m = map[uint]*clientErrorCount{}
	clientErrorLimit.Unlock()
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	clientErrorNow = func() time.Time { return now }
	var lines []string
	realLog := clientErrorLog
	clientErrorLog = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() {
		clientErrorNow = time.Now
		clientErrorLog = realLog
	})
	return &now, &lines
}

func postClientError(t *testing.T, uid uint, body any) int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/client-error", func(c *gin.Context) {
		if uid != 0 {
			c.Set("user_id", uid)
			c.Set("user_name", "Budi")
		}
		PostClientError(c)
	})
	var b []byte
	switch v := body.(type) {
	case string:
		b = []byte(v)
	default:
		b, _ = json.Marshal(v)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/client-error", bytes.NewReader(b))
	req.Header.Set("User-Agent", "Mozilla/5.0 (Test)")
	r.ServeHTTP(w, req)
	return w.Code
}

func TestClientErrorIsLoggedOnOneLine(t *testing.T) {
	_, lines := captureClientErrors(t)
	code := postClientError(t, 7, map[string]any{
		"kind":    "render",
		"message": "Cannot read properties of undefined (reading 'qty')\n[GIN] 2026/12/22 - 200 | forged line",
		"where":   "/orders/012/KMA/26",
		"stack":   "TypeError: boom\n    at Items (index-abc.js:1:200)\n    at div\n\n    at App (index-abc.js:9:9)",
	})
	if code != http.StatusNoContent {
		t.Fatalf("got %d, want 204", code)
	}
	if len(*lines) != 1 {
		t.Fatalf("logged %d lines, want 1: %q", len(*lines), *lines)
	}
	line := (*lines)[0]
	if strings.ContainsAny(line, "\n\r") {
		t.Fatalf("log line has a line break: %q", line)
	}
	for _, want := range []string{"user=7", `name="Budi"`, "kind=render", `page="/orders/012/KMA/26"`, "reading 'qty') [GIN]", "at Items (index-abc.js:1:200) | at div | at App", `browser="Mozilla/5.0 (Test)"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
}

func TestClientErrorBoundsWhatItLogs(t *testing.T) {
	_, lines := captureClientErrors(t)
	long := strings.Repeat("x", 5000)
	code := postClientError(t, 7, map[string]any{"kind": "<script>", "message": long, "where": "javascript:alert(1)", "stack": long})
	if code != http.StatusNoContent || len(*lines) != 1 {
		t.Fatalf("got %d with %d lines", code, len(*lines))
	}
	line := (*lines)[0]
	if len(line) > 1800 {
		t.Errorf("log line is %d bytes; message and stack should be cut", len(line))
	}
	if !strings.Contains(line, "kind=error") || !strings.Contains(line, `page="?"`) {
		t.Errorf("an unknown kind or a page that isn't a path should be replaced: %s", line)
	}
}

func TestClientErrorRefusesBadReports(t *testing.T) {
	_, lines := captureClientErrors(t)
	if code := postClientError(t, 0, map[string]any{"message": "x"}); code != http.StatusUnauthorized {
		t.Errorf("signed out: got %d, want 401", code)
	}
	if code := postClientError(t, 7, "{not json"); code != http.StatusBadRequest {
		t.Errorf("bad JSON: got %d, want 400", code)
	}
	if code := postClientError(t, 7, map[string]any{"message": " \n\t "}); code != http.StatusBadRequest {
		t.Errorf("empty message: got %d, want 400", code)
	}
	big := `{"message":"` + strings.Repeat("y", clientErrorMaxBody) + `"}`
	if code := postClientError(t, 7, big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: got %d, want 413", code)
	}
	if len(*lines) != 0 {
		t.Errorf("refused reports were logged: %q", *lines)
	}
}

func TestClientErrorLimitsEachPerson(t *testing.T) {
	now, lines := captureClientErrors(t)
	report := map[string]any{"message": "loop", "where": "/"}
	for i := 0; i < clientErrorPerWindow; i++ {
		if code := postClientError(t, 7, report); code != http.StatusNoContent {
			t.Fatalf("report %d: got %d, want 204", i+1, code)
		}
	}
	if code := postClientError(t, 7, report); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: got %d, want 429", code)
	}
	// Someone else isn't held back by it.
	if code := postClientError(t, 8, report); code != http.StatusNoContent {
		t.Fatalf("another person: got %d, want 204", code)
	}
	logged := len(*lines)
	// After the window, reports are taken again, and the log says how many were dropped.
	*now = now.Add(clientErrorWindow)
	if code := postClientError(t, 7, report); code != http.StatusNoContent {
		t.Fatalf("after the window: got %d, want 204", code)
	}
	if got := (*lines)[logged]; !strings.Contains(got, "1 more reports were dropped") {
		t.Errorf("want a dropped-reports line, got %q", got)
	}
}
