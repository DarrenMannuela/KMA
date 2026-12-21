package handler

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DarrenMannuela/KMA/internal/live"
	"github.com/gin-gonic/gin"
)

// Who has which invoice, delivery or order open right now, so the app can
// show "Budi is editing this" on the record and beside it in the lists.
//
// Each open KMA tab reports where it is every 15 seconds (and at once when
// it moves, hides or closes); an entry not reported for presenceTTL is gone.
// It lives in memory only: it's about the last minute, a restart forgets
// it, and the tabs fill it in again within 15 seconds.
const (
	presenceTTL         = 45 * time.Second
	presenceTabsPerUser = 20
)

var presenceKinds = map[string]bool{"invoice": true, "delivery": true, "order": true}

// A tab's own random id, made by the browser when the tab opens.
var presenceTabID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

type presenceKey struct {
	user uint
	tab  string
}

type presenceEntry struct {
	UserID  uint      `json:"user_id"`
	Name    string    `json:"name"`
	Kind    string    `json:"kind"`
	ID      string    `json:"id"`
	Editing bool      `json:"editing"`
	Since   time.Time `json:"since"`
	seen    time.Time
}

var presence = struct {
	sync.Mutex
	m map[presenceKey]*presenceEntry
}{m: map[presenceKey]*presenceEntry{}}

// presenceNow is time.Now, replaceable in tests.
var presenceNow = time.Now

// presenceMoved tells the other tabs at once when someone opens or leaves
// a record or starts or stops editing it, so "Budi is editing this" shows
// within a second; a report that changes nothing stays quiet (see
// internal/live). Replaceable in tests.
var presenceMoved = func(uid uint, tab string) {
	live.Publish(live.Event{What: "presence", Tab: tab, User: uid})
}

type presenceReport struct {
	Tab     string `json:"tab"`
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Editing bool   `json:"editing"`
}

// PostPresence records where the calling tab is (kind "" = on no record, or
// leaving) and answers who else is on which record:
// {"others": [{user_id, name, kind, id, editing, since}]}, the caller's own
// tabs left out, one entry per person and record.
func PostPresence(c *gin.Context) {
	uidVal, _ := c.Get("user_id")
	uid, ok := uidVal.(uint)
	if !ok || uid == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "not authenticated"})
		return
	}
	var r presenceReport
	if err := c.ShouldBindJSON(&r); err != nil || !presenceTabID.MatchString(r.Tab) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "presence needs a tab id"})
		return
	}
	r.ID = strings.TrimSpace(r.ID)
	if r.Kind != "" && (!presenceKinds[r.Kind] || r.ID == "" || len(r.ID) > 100) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "presence is for an invoice, delivery or order"})
		return
	}
	name := strings.TrimSpace(c.GetString("user_name"))
	if name == "" {
		name, _, _ = strings.Cut(c.GetString("user_email"), "@")
	}
	others, moved := reportPresence(uid, name, r)
	if moved {
		presenceMoved(uid, r.Tab)
	}
	c.JSON(http.StatusOK, gin.H{"others": others})
}

// reportPresence records the report and answers everyone else's places,
// and whether the others' view of this person changed (a record opened or
// left, editing started or stopped).
func reportPresence(uid uint, name string, r presenceReport) ([]presenceEntry, bool) {
	now := presenceNow()
	presence.Lock()
	defer presence.Unlock()

	mine := 0
	var oldest *presenceKey
	for k, e := range presence.m {
		if now.Sub(e.seen) > presenceTTL {
			delete(presence.m, k)
			continue
		}
		if k.user == uid && k.tab != r.Tab {
			mine++
			if oldest == nil || e.seen.Before(presence.m[*oldest].seen) {
				kk := k
				oldest = &kk
			}
		}
	}

	key := presenceKey{uid, r.Tab}
	moved := false
	if r.Kind == "" {
		if _, was := presence.m[key]; was {
			delete(presence.m, key)
			moved = true
		}
	} else {
		e := presence.m[key]
		// One person can't fill the list with made-up tabs: a new one
		// past the limit pushes out their oldest.
		if e == nil && mine >= presenceTabsPerUser && oldest != nil {
			delete(presence.m, *oldest)
		}
		if e == nil || e.Kind != r.Kind || e.ID != r.ID {
			e = &presenceEntry{UserID: uid, Kind: r.Kind, ID: r.ID, Since: now}
			presence.m[key] = e
			moved = true
		}
		if e.Editing != r.Editing || e.Name != name {
			moved = true
		}
		e.Name, e.Editing, e.seen = name, r.Editing, now
	}

	// Everyone else, one entry per person and record (editing if any of
	// their tabs is, since the earliest).
	type who struct {
		user     uint
		kind, id string
	}
	merged := map[who]*presenceEntry{}
	for k, e := range presence.m {
		if k.user == uid {
			continue
		}
		w := who{k.user, e.Kind, e.ID}
		if m := merged[w]; m != nil {
			m.Editing = m.Editing || e.Editing
			if e.Since.Before(m.Since) {
				m.Since = e.Since
			}
			continue
		}
		cp := *e
		merged[w] = &cp
	}
	others := make([]presenceEntry, 0, len(merged))
	for _, e := range merged {
		others = append(others, *e)
	}
	sort.Slice(others, func(i, j int) bool {
		a, b := others[i], others[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Since.Before(b.Since)
	})
	return others, moved
}
