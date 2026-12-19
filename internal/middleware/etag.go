package middleware

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// ETag lets a browser skip downloading an answer it already has. Every
// successful GET gets an ETag (a hash of its body) and "Cache-Control:
// private, no-cache": the browser keeps the answer, and next time asks
// with If-None-Match; when nothing changed it gets 304 and no body, and
// uses its copy. The pages ask for whole lists (orders, invoices, items…)
// whenever something may have changed, and every 15 seconds while someone
// else is editing the same record, so most of those asks find nothing new.
//
// The answer is still built in full, to hash it: this saves the network
// and the phone, not the server. A body is only the same when it's byte
// for byte the same, so two people never share an answer meant for one.
func ETag() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodGet {
			c.Next()
			return
		}
		w := &bufferedWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		c.Writer = w.ResponseWriter

		status := w.Status()
		body := w.buf.Bytes()
		if status == http.StatusOK && len(body) > 0 {
			sum := sha256.Sum256(body)
			tag := `"` + hex.EncodeToString(sum[:16]) + `"`
			h := c.Writer.Header()
			h.Set("ETag", tag)
			h.Set("Cache-Control", "private, no-cache")
			if etagMatches(c.GetHeader("If-None-Match"), tag) {
				h.Del("Content-Length")
				c.Writer.WriteHeader(http.StatusNotModified)
				c.Writer.WriteHeaderNow()
				return
			}
		}
		c.Writer.WriteHeader(status)
		if len(body) == 0 {
			c.Writer.WriteHeaderNow()
			return
		}
		_, _ = c.Writer.Write(body)
	}
}

// etagMatches reads If-None-Match: a list of tags, or *. nginx marks a tag
// weak (W/"…") when it compresses the answer, so the W/ is ignored.
func etagMatches(header, tag string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || strings.TrimPrefix(part, "W/") == tag {
			return true
		}
	}
	return false
}

// bufferedWriter holds a handler's answer until it's finished, so ETag can
// hash it before anything is sent.
type bufferedWriter struct {
	gin.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (w *bufferedWriter) WriteHeader(code int) { w.status = code }
func (w *bufferedWriter) WriteHeaderNow()      {}
func (w *bufferedWriter) Write(b []byte) (int, error) {
	return w.buf.Write(b)
}
func (w *bufferedWriter) WriteString(s string) (int, error) {
	return w.buf.WriteString(s)
}
func (w *bufferedWriter) Status() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
func (w *bufferedWriter) Size() int     { return w.buf.Len() }
func (w *bufferedWriter) Written() bool { return w.status != 0 || w.buf.Len() > 0 }
func (w *bufferedWriter) Flush()        {}
