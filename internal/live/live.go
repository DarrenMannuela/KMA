// Package live tells every open KMA tab the moment something is saved, so
// a change one person makes shows up on everyone else's screen within about
// a second, instead of at their next refresh.
//
// Each visible tab keeps one connection open to GET /api/v1/events (a
// Server-Sent Events stream). After any successful change (POST, PATCH,
// PUT or DELETE answered below 400) every stream gets
//
//	event: change
//	data: {"tab":"<the tab that saved it>","user":7,"tabs":12}
//
// and the tabs fetch what they show again: the lists come back "304, nothing
// new" except the ones that changed (see middleware/etag.go). "tabs" is how
// many are listening: each waits longer between refreshes the more there
// are (40 ms per tab, at least 2 seconds), so however many people are on,
// all the refreshes together stay around 400 requests a second. The message
// says only that something changed, never what, so it carries no data a
// person couldn't already fetch. "presence" works the same way for someone
// opening, leaving or starting to edit a record (see PresenceHandler.go).
//
// Everything is in memory: a restart drops the streams, the browsers
// reconnect within seconds and fetch everything again.
package live

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// Limits, variables so the tests can shorten them.
var (
	// A comment line this often keeps the connection from looking idle to
	// nginx (proxy_read_timeout is 60s) and to phones' networks.
	keepAlive = 25 * time.Second
	// A stream ends after this and the browser opens a new one, which
	// checks the session again: someone signed out or deactivated stops
	// hearing about changes within this long.
	maxAge = 5 * time.Minute
)

const (
	perUser = 10  // streams one person can hold (one per visible tab)
	total   = 300 // streams in all
	backlog = 16  // events waiting for a slow tab before newer ones are dropped
)

// A tab's own random id, made by the browser (the same id presence uses).
var tabID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// Event is one message to the tabs.
type Event struct {
	What string `json:"-"`             // "change" or "presence": the SSE event name
	Tab  string `json:"tab,omitempty"` // the tab it came from, so that tab can skip it
	User uint   `json:"user"`
	Tabs int    `json:"tabs"` // streams open when it was sent (set by Publish)
}

type listener struct {
	user uint
	ch   chan Event
}

var hub = struct {
	sync.Mutex
	subs   map[*listener]struct{}
	closed bool
	done   chan struct{}
}{subs: map[*listener]struct{}{}, done: make(chan struct{})}

var (
	errTooManyForUser = errors.New("too many live connections for one person")
	errFull           = errors.New("too many live connections")
	errClosed         = errors.New("server is stopping")
)

func subscribe(user uint) (*listener, error) {
	hub.Lock()
	defer hub.Unlock()
	if hub.closed {
		return nil, errClosed
	}
	if len(hub.subs) >= total {
		return nil, errFull
	}
	mine := 0
	for l := range hub.subs {
		if l.user == user {
			mine++
		}
	}
	if mine >= perUser {
		return nil, errTooManyForUser
	}
	l := &listener{user: user, ch: make(chan Event, backlog)}
	hub.subs[l] = struct{}{}
	return l, nil
}

func unsubscribe(l *listener) {
	hub.Lock()
	delete(hub.subs, l)
	hub.Unlock()
}

// Publish tells every open stream. It never waits: a tab whose backlog is
// full already has changes waiting, which is all it needs to know.
func Publish(e Event) {
	hub.Lock()
	defer hub.Unlock()
	e.Tabs = len(hub.subs)
	for l := range hub.subs {
		select {
		case l.ch <- e:
		default:
		}
	}
}

// Close ends every stream at once and refuses new ones. The server calls
// it when stopping (http.Server.RegisterOnShutdown), so a deploy doesn't
// wait 20 seconds for streams that would never end by themselves.
func Close() {
	hub.Lock()
	defer hub.Unlock()
	if !hub.closed {
		hub.closed = true
		close(hub.done)
	}
}

// TabOf is the calling tab's id from the X-Tab header, or "" when there
// isn't a valid one.
func TabOf(c *gin.Context) string {
	if t := c.GetHeader("X-Tab"); tabID.MatchString(t) {
		return t
	}
	return ""
}

func userOf(c *gin.Context) uint {
	v, _ := c.Get("user_id")
	id, _ := v.(uint)
	return id
}

// AnnounceChanges publishes a "change" after every successful write that
// passes through it, except on the paths given (gin full paths, e.g.
// "/api/v1/presence", which is about where people are, not a change).
// Runs after the handler, so the change is saved before anyone hears of it.
func AnnounceChanges(except ...string) gin.HandlerFunc {
	skip := map[string]bool{}
	for _, p := range except {
		skip[p] = true
	}
	return func(c *gin.Context) {
		c.Next()
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return
		}
		if c.Writer.Status() >= 400 || skip[c.FullPath()] {
			return
		}
		Publish(Event{What: "change", Tab: TabOf(c), User: userOf(c)})
	}
}

// Stream is GET /api/v1/events. It must run without the ETag middleware,
// which holds a GET's answer until it's finished: this one never is.
func Stream(c *gin.Context) {
	l, err := subscribe(userOf(c))
	switch {
	case errors.Is(err, errTooManyForUser):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many open tabs; close some and reload"})
		return
	case err != nil:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "live updates are busy, try again in a moment"})
		return
	}
	defer unsubscribe(l)

	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Accel-Buffering", "no") // nginx: pass each message on at once
	c.Status(http.StatusOK)

	// retry: how long the browser waits before reconnecting. hello: the
	// tab knows it's connected (and, after a gap, to catch up).
	if !send(c, "retry: 3000\n\nevent: hello\ndata: {}\n\n") {
		return
	}
	ping := time.NewTicker(keepAlive)
	defer ping.Stop()
	end := time.NewTimer(maxAge)
	defer end.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-hub.done:
			return
		case <-end.C:
			return
		case <-ping.C:
			if !send(c, ": ping\n\n") {
				return
			}
		case e := <-l.ch:
			data, _ := json.Marshal(e)
			if !send(c, fmt.Sprintf("event: %s\ndata: %s\n\n", e.What, data)) {
				return
			}
		}
	}
}

func send(c *gin.Context, s string) bool {
	if _, err := c.Writer.WriteString(s); err != nil {
		return false
	}
	c.Writer.Flush()
	return true
}
