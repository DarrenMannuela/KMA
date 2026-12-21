package live

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// reset gives each test a fresh hub (Close can't be undone otherwise).
func reset(t *testing.T) {
	t.Helper()
	hub.Lock()
	hub.subs = map[*listener]struct{}{}
	hub.closed = false
	hub.done = make(chan struct{})
	hub.Unlock()
	t.Cleanup(Close)
}

// server is the app in miniature: a stand-in for the session check (user
// from X-Test-User, default 7), the stream, and writes that do and don't
// count as changes.
func server(t *testing.T) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		id, _ := strconv.Atoi(c.GetHeader("X-Test-User"))
		if id == 0 {
			id = 7
		}
		c.Set("user_id", uint(id))
	})
	r.GET("/events", Stream)
	g := r.Group("/", AnnounceChanges("/presence"))
	g.POST("/thing", func(c *gin.Context) { c.Status(http.StatusCreated) })
	g.GET("/thing", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })
	g.DELETE("/thing/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	g.POST("/bad", func(c *gin.Context) { c.JSON(http.StatusBadRequest, gin.H{"error": "no"}) })
	g.POST("/presence", func(c *gin.Context) { c.Status(http.StatusOK) })
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

type message struct{ event, data string }

// listen opens a stream and passes on each message (a ": ping" comment
// comes through as event "comment"); the channel closes when it ends.
func listen(t *testing.T, srv *httptest.Server, user int) (<-chan message, *http.Response) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/events", nil)
	req.Header.Set("X-Test-User", strconv.Itoa(user))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	out := make(chan message, 64)
	if res.StatusCode != http.StatusOK {
		close(out)
		return out, res
	}
	go func() {
		defer close(out)
		rd := bufio.NewReader(res.Body)
		var m message
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case line == "":
				if m.event != "" {
					out <- m
				}
				m = message{}
			case strings.HasPrefix(line, ": "):
				out <- message{event: "comment", data: line[2:]}
			case strings.HasPrefix(line, "event: "):
				m.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				m.data = line[6:]
			}
		}
	}()
	return out, res
}

func next(t *testing.T, ch <-chan message) message {
	t.Helper()
	select {
	case m, ok := <-ch:
		if !ok {
			t.Fatal("the stream ended")
		}
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("no message within 2s")
	}
	return message{}
}

func call(t *testing.T, srv *httptest.Server, method, path, tab string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, nil)
	if tab != "" {
		req.Header.Set("X-Tab", tab)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
}

func TestStreamHearsOnlySavedChanges(t *testing.T) {
	reset(t)
	srv := server(t)
	ch, res := listen(t, srv, 7)
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	if res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatal("nginx would hold the messages back")
	}
	if m := next(t, ch); m.event != "hello" {
		t.Fatalf("first message %+v, want hello", m)
	}

	call(t, srv, http.MethodPost, "/thing", "tab-saved0001")
	if m := next(t, ch); m.event != "change" || m.data != `{"tab":"tab-saved0001","user":7,"tabs":1}` {
		t.Fatalf("after a save: %+v", m)
	}

	// None of these is a saved change: a refused write, a presence report,
	// a read. The next message must be the delete's, not one of theirs.
	call(t, srv, http.MethodPost, "/bad", "tab-refused01")
	call(t, srv, http.MethodPost, "/presence", "tab-presence1")
	call(t, srv, http.MethodGet, "/thing", "tab-reading01")
	call(t, srv, http.MethodDelete, "/thing/1", "x") // not a valid tab id: left out
	if m := next(t, ch); m.event != "change" || m.data != `{"user":7,"tabs":1}` {
		t.Fatalf("after a delete: %+v", m)
	}
}

func TestStreamsArePerPersonLimited(t *testing.T) {
	reset(t)
	srv := server(t)
	for i := 0; i < perUser; i++ {
		ch, _ := listen(t, srv, 9)
		next(t, ch) // hello: it's counted
	}
	if _, res := listen(t, srv, 9); res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("one stream too many answered %d, want 429", res.StatusCode)
	}
	ch, res := listen(t, srv, 10)
	if res.StatusCode != http.StatusOK || next(t, ch).event != "hello" {
		t.Fatalf("someone else was refused: %d", res.StatusCode)
	}
}

func TestCloseEndsStreamsAtOnce(t *testing.T) {
	reset(t)
	srv := server(t)
	ch, _ := listen(t, srv, 7)
	next(t, ch)
	Close()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("a message after Close")
		}
	case <-time.After(time.Second):
		t.Fatal("the stream outlived Close by a second")
	}
	if _, res := listen(t, srv, 7); res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a new stream while stopping answered %d, want 503", res.StatusCode)
	}
}

func TestStreamPingsAndEndsWhenOld(t *testing.T) {
	reset(t)
	oldKeep, oldAge := keepAlive, maxAge
	keepAlive, maxAge = 40*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { keepAlive, maxAge = oldKeep, oldAge })
	srv := server(t)
	ch, _ := listen(t, srv, 7)
	next(t, ch)
	if m := next(t, ch); m.event != "comment" || m.data != "ping" {
		t.Fatalf("want a ping, got %+v", m)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return // ended: the browser reconnects, and its session is checked again
			}
		case <-deadline:
			t.Fatal("the stream didn't end at its maximum age")
		}
	}
}

func TestPublishNeverWaitsForASlowTab(t *testing.T) {
	reset(t)
	l, err := subscribe(7)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe(l)
	done := make(chan struct{})
	go func() {
		for i := 0; i < backlog*4; i++ {
			Publish(Event{What: "change"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Publish waited for a tab that wasn't reading")
	}
	if len(l.ch) != backlog {
		t.Fatalf("backlog %d, want %d", len(l.ch), backlog)
	}
}
