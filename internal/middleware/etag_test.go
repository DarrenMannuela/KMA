package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func etagRouter(body *string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(ETag())
	r.GET("/list", func(c *gin.Context) { c.Data(http.StatusOK, "application/json", []byte(*body)) })
	r.GET("/missing", func(c *gin.Context) { c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"}) })
	r.GET("/empty", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	r.POST("/list", func(c *gin.Context) { c.JSON(http.StatusCreated, gin.H{"ok": true}) })
	return r
}

func get(r *gin.Engine, method, path, inm string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// A list the browser already has comes back as 304 with no body; a changed
// one comes back whole with a new tag.
func TestETagAnswersNotModified(t *testing.T) {
	body := `[{"id":"001/KMA/26"}]`
	r := etagRouter(&body)
	w := get(r, http.MethodGet, "/list", "")
	tag := w.Header().Get("ETag")
	if w.Code != http.StatusOK || w.Body.String() != body || tag == "" || w.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("first: %d %q tag=%q cc=%q", w.Code, w.Body.String(), tag, w.Header().Get("Cache-Control"))
	}
	for _, inm := range []string{tag, "W/" + tag, `"other", ` + tag, "*"} {
		w = get(r, http.MethodGet, "/list", inm)
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != tag {
			t.Fatalf("If-None-Match %s: %d %q", inm, w.Code, w.Body.String())
		}
	}
	body = `[{"id":"001/KMA/26"},{"id":"002/KMA/26"}]`
	w = get(r, http.MethodGet, "/list", tag)
	if w.Code != http.StatusOK || w.Body.String() != body || w.Header().Get("ETag") == tag {
		t.Fatalf("changed: %d %q", w.Code, w.Body.String())
	}
}

// Errors, empty answers and writes pass through untouched and untagged.
func TestETagLeavesOtherAnswersAlone(t *testing.T) {
	body := "[]"
	r := etagRouter(&body)
	if w := get(r, http.MethodGet, "/missing", "*"); w.Code != http.StatusNotFound || w.Header().Get("ETag") != "" || w.Body.Len() == 0 {
		t.Fatalf("404: %d %q %q", w.Code, w.Header().Get("ETag"), w.Body.String())
	}
	if w := get(r, http.MethodGet, "/empty", ""); w.Code != http.StatusNoContent || w.Header().Get("ETag") != "" {
		t.Fatalf("204: %d", w.Code)
	}
	if w := get(r, http.MethodPost, "/list", "*"); w.Code != http.StatusCreated || w.Header().Get("ETag") != "" || w.Body.Len() == 0 {
		t.Fatalf("POST: %d %q", w.Code, w.Body.String())
	}
}
