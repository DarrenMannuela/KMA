package handler

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
)

// When the app breaks in someone's browser (a page that fails to draw, an
// error nothing caught), the browser reports it here so it lands in this
// server's log instead of staying on one person's screen:
//
//	docker logs kma_backend 2>&1 | grep "browser error"
//
// One line per report: who, which page, what broke, and the first lines of
// where in the code. Nothing is stored; the log is the record.
//
// Everything in a report comes from the browser, so it's treated as
// untrusted: bounded in size, stripped of control characters (no forged
// log lines), and limited per person so a page stuck in a loop can't
// flood the log.

const (
	clientErrorMaxBody   = 16 << 10 // bytes of JSON accepted
	clientErrorPerWindow = 20       // reports per person per window
	clientErrorWindow    = 10 * time.Minute
)

type clientErrorReport struct {
	Kind    string `json:"kind"`    // render | error | rejection
	Message string `json:"message"` // the error's message
	Where   string `json:"where"`   // the page's path, e.g. /orders/012/KMA/26
	Stack   string `json:"stack"`   // the error's stack, as the browser gives it
}

var clientErrorKinds = map[string]bool{"render": true, "error": true, "rejection": true}

var clientErrorLimit = struct {
	sync.Mutex
	m map[uint]*clientErrorCount
}{m: map[uint]*clientErrorCount{}}

type clientErrorCount struct {
	since   time.Time
	n       int
	dropped int
}

// clientErrorNow is time.Now, replaceable in tests.
var clientErrorNow = time.Now

// clientErrorLog writes the line; replaceable in tests.
var clientErrorLog = func(format string, args ...any) { log.Printf(format, args...) }

// PostClientError is POST /api/v1/client-error: logs one browser crash
// report and answers 204. Over the per-person limit it answers 429 and
// logs nothing (beyond one line saying reports are being dropped).
func PostClientError(c *gin.Context) {
	uidVal, _ := c.Get("user_id")
	uid, ok := uidVal.(uint)
	if !ok || uid == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "not authenticated"})
		return
	}

	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, clientErrorMaxBody+1))
	if err != nil || len(raw) > clientErrorMaxBody {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "report too large"})
		return
	}
	var rep clientErrorReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid report"})
		return
	}
	msg := oneLine(rep.Message, 300)
	if msg == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "message is required"})
		return
	}

	now := clientErrorNow()
	clientErrorLimit.Lock()
	count := clientErrorLimit.m[uid]
	if count == nil || now.Sub(count.since) >= clientErrorWindow {
		if count != nil && count.dropped > 0 {
			clientErrorLog("browser error: user=%d: %d more reports were dropped (over %d per %s)", uid, count.dropped, clientErrorPerWindow, clientErrorWindow)
		}
		count = &clientErrorCount{since: now}
		clientErrorLimit.m[uid] = count
	}
	count.n++
	over := count.n > clientErrorPerWindow
	if over {
		count.dropped++
	}
	clientErrorLimit.Unlock()
	if over {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many reports"})
		return
	}

	kind := rep.Kind
	if !clientErrorKinds[kind] {
		kind = "error"
	}
	where := oneLine(rep.Where, 200)
	if !strings.HasPrefix(where, "/") {
		where = "?"
	}
	name, _ := c.Get("user_name")
	nameStr, _ := name.(string)
	clientErrorLog("browser error: user=%d name=%q kind=%s page=%q message=%q at=%q browser=%q",
		uid, oneLine(nameStr, 60), kind, where, msg, stackHead(rep.Stack, 6, 900), oneLine(c.GetHeader("User-Agent"), 160))
	c.Status(http.StatusNoContent)
}

// oneLine makes browser-supplied text safe for a single log line: control
// characters (newlines included) become spaces, runs of space collapse,
// and it's cut to max runes.
func oneLine(s string, max int) string {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if n >= max {
			b.WriteString("…")
			break
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// stackHead keeps the first lines of a stack (where it broke, not the
// framework underneath), joined with " | " on one line.
func stackHead(stack string, lines, max int) string {
	var keep []string
	for _, l := range strings.Split(stack, "\n") {
		if l = oneLine(l, max); l != "" {
			keep = append(keep, l)
		}
		if len(keep) == lines {
			break
		}
	}
	return oneLine(strings.Join(keep, " | "), max)
}
