package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ── Change history ──────────────────────────────────────────────────────────
//
// Every change to an order (and its items), an invoice, a delivery (and its
// lines), a Kas Bon or a Bukti Kas (see FinanceHistory.go) is written to
// change_logs in the same transaction as the change itself, so the history never shows a change that didn't happen
// or misses one that did. GET /history reads it back for one record.
//
// Actions: created, updated, renamed, cancelled, reactivated, deleted,
// restored; line_added, line_changed, line_removed, line_restored (an
// order's items, a delivery's or Kas Bon's lines; Subject names the line);
// lines_added (many at once; Subject is how many); photo_added,
// photo_removed, photo_restored (a delivery's photos); formatted
// (an invoice's print-page formatting); recalculated (an invoice's sums
// following its order's items).

// actor is who makes a request, as the auth middleware found them.
type actor struct {
	id   uint
	name string
}

type actorKey struct{}

func actorOf(c *gin.Context) actor {
	uid, _ := c.Get("user_id")
	id, _ := uid.(uint)
	name := strings.TrimSpace(c.GetString("user_name"))
	if name == "" {
		name, _, _ = strings.Cut(c.GetString("user_email"), "@")
	}
	return actor{id, name}
}

// connectAs is Connect() carrying who makes the request, for the history.
// Its context is never cancelled, so a save the browser stopped waiting for
// still finishes, as it always has.
func connectAs(c *gin.Context) *gorm.DB {
	return Connect().WithContext(context.WithValue(context.Background(), actorKey{}, actorOf(c)))
}

// actorIn is who the transaction works for (nobody, in a test that didn't
// say).
func actorIn(tx *gorm.DB) actor {
	if tx.Statement != nil && tx.Statement.Context != nil {
		if a, ok := tx.Statement.Context.Value(actorKey{}).(actor); ok {
			return a
		}
	}
	return actor{}
}

// fieldChange is one column's value before and after, as JSON (a date, a
// number, a string or null), for the page to show in its own format.
type fieldChange struct {
	Field string          `json:"field"`
	From  json.RawMessage `json:"from"`
	To    json.RawMessage `json:"to"`
}

// change is one entry to write.
type change struct {
	kind     string
	recordId string
	orderId  *string
	action   string
	subject  string
	changes  []fieldChange
	// distinct: other lines of the record can have this subject's name, so
	// it only follows on from an entry it carries on from.
	distinct bool
}

var historyNow = time.Now

// One person's edits to the same thing, a moment apart, read as one entry:
// typing a quantity in three saves isn't three changes.
const historyMergeWithin = 2 * time.Minute

var mergeableActions = map[string]bool{"photo_added": true, "updated": true, "line_changed": true, "formatted": true, "recalculated": true}

// Actions that are about their fields, and say nothing without one.
var fieldActions = map[string]bool{"updated": true, "line_changed": true, "recalculated": true}

// record writes a change to the history, folding it into the record's
// latest entry when that is the same person doing the same thing within
// historyMergeWithin. A field changed back to where it started drops out,
// and an edit undone altogether leaves no entry.
func record(tx *gorm.DB, ch change) error {
	if ch.changes == nil {
		ch.changes = []fieldChange{}
	}
	who := actorIn(tx)
	now := historyNow()
	if mergeableActions[ch.action] {
		var last dto.ChangeLog
		err := tx.Where("kind = ? AND record_id = ?", ch.kind, ch.recordId).Order("id DESC").First(&last).Error
		switch {
		case err == nil && last.Action == ch.action && last.Subject == ch.subject && last.UserId == who.id && now.Sub(last.At) < historyMergeWithin:
			var prev []fieldChange
			if err := json.Unmarshal([]byte(last.Changes), &prev); err != nil {
				prev = nil
			}
			if ch.distinct && !follows(prev, ch.changes) {
				break
			}
			merged := mergeChanges(prev, ch.changes)
			if len(merged) == 0 && fieldActions[ch.action] {
				return tx.Delete(&last).Error
			}
			b, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			return tx.Model(&last).Updates(map[string]interface{}{"changes": string(b), "at": now}).Error
		case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}
	}
	if len(ch.changes) == 0 && fieldActions[ch.action] {
		return nil
	}
	b, err := json.Marshal(ch.changes)
	if err != nil {
		return err
	}
	return tx.Create(&dto.ChangeLog{
		Kind: ch.kind, RecordId: ch.recordId, OrderId: ch.orderId, Action: ch.action, Subject: ch.subject,
		Changes: string(b), UserId: who.id, UserName: who.name, At: now,
	}).Error
}

// follows says whether next starts where prev left off: every field in both
// is still what prev made it.
func follows(prev, next []fieldChange) bool {
	for _, n := range next {
		for _, p := range prev {
			if p.Field == n.Field && !bytes.Equal(p.To, n.From) {
				return false
			}
		}
	}
	return true
}

// mergeChanges folds next into prev: a field in both keeps its first
// "from" and takes the new "to", and goes if that's where it started.
func mergeChanges(prev, next []fieldChange) []fieldChange {
	out := append([]fieldChange{}, prev...)
	for _, n := range next {
		found := false
		for i := range out {
			if out[i].Field != n.Field {
				continue
			}
			found = true
			out[i].To = n.To
			if bytes.Equal(out[i].From, out[i].To) {
				out = append(out[:i], out[i+1:]...)
			}
			break
		}
		if !found {
			out = append(out, n)
		}
	}
	return out
}

// changedFields compares two rows of one model on the given columns (their
// JSON names), in the model's field order, and lists those that differ.
// Times count as the same when they're the same instant.
func changedFields(before, after any, cols ...string) []fieldChange {
	want := map[string]bool{}
	for _, c := range cols {
		want[c] = true
	}
	bv, av := reflect.Indirect(reflect.ValueOf(before)), reflect.Indirect(reflect.ValueOf(after))
	t := bv.Type()
	out := []fieldChange{}
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" || !want[name] {
			continue
		}
		b, a := bv.Field(i).Interface(), av.Field(i).Interface()
		if sameInstant(b, a) {
			continue
		}
		from, err1 := json.Marshal(b)
		to, err2 := json.Marshal(a)
		if err1 != nil || err2 != nil || bytes.Equal(from, to) {
			continue
		}
		out = append(out, fieldChange{Field: name, From: from, To: to})
	}
	return out
}

func sameInstant(a, b any) bool {
	switch x := a.(type) {
	case time.Time:
		y, ok := b.(time.Time)
		return ok && x.Equal(y)
	case *time.Time:
		y, ok := b.(*time.Time)
		return ok && x != nil && y != nil && x.Equal(*y)
	}
	return false
}

// valuesOf lists a new or removed row's columns as changes from or to
// nothing (added: to = value; removed: from = value), in the model's field
// order. A column that is null is left out.
func valuesOf(row any, added bool, cols ...string) []fieldChange {
	want := map[string]bool{}
	for _, c := range cols {
		want[c] = true
	}
	v := reflect.Indirect(reflect.ValueOf(row))
	out := []fieldChange{}
	for i := 0; i < v.NumField(); i++ {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
		if !want[name] {
			continue
		}
		val, err := json.Marshal(v.Field(i).Interface())
		if err != nil || string(val) == "null" {
			continue
		}
		f := fieldChange{Field: name, From: json.RawMessage("null"), To: val}
		if !added {
			f.From, f.To = val, json.RawMessage("null")
		}
		out = append(out, f)
	}
	return out
}

// namedClients shows a client or contact by name instead of its number:
// client_id becomes "client", client_contact_id "client_contact". A name is
// kept as it was when the change was made.
func namedClients(tx *gorm.DB, changes []fieldChange) []fieldChange {
	for i, f := range changes {
		switch f.Field {
		case "client_id":
			changes[i] = fieldChange{Field: "client", From: clientName(tx, f.From, &dto.Client{}), To: clientName(tx, f.To, &dto.Client{})}
		case "client_contact_id":
			changes[i] = fieldChange{Field: "client_contact", From: clientName(tx, f.From, &dto.ClientContact{}), To: clientName(tx, f.To, &dto.ClientContact{})}
		}
	}
	return changes
}

func clientName(tx *gorm.DB, raw json.RawMessage, model any) json.RawMessage {
	var id *uint64
	if json.Unmarshal(raw, &id) != nil || id == nil {
		return json.RawMessage("null")
	}
	var name string
	col := "client_name"
	if _, ok := model.(*dto.ClientContact); ok {
		col = "name"
	}
	if err := tx.Model(model).Where("id = ?", *id).Pluck(col, &name).Error; err != nil || name == "" {
		name = "#" + strconv.FormatUint(*id, 10)
	}
	b, _ := json.Marshal(name)
	return b
}

// moveHistory carries a record's history to its new number when it's
// renamed (an order's takes its invoices' and deliveries' along).
func moveHistory(tx *gorm.DB, kind, from, to string) error {
	if from == to {
		return nil
	}
	if err := tx.Model(&dto.ChangeLog{}).Where("kind = ? AND record_id = ?", kind, from).Update("record_id", to).Error; err != nil {
		return err
	}
	if kind != "order" {
		return nil
	}
	return tx.Model(&dto.ChangeLog{}).Where("order_id = ?", from).Update("order_id", to).Error
}

// renamed is the entry for a new number.
func renamed(kind, from, to string, orderId *string) change {
	f, _ := json.Marshal(from)
	t, _ := json.Marshal(to)
	return change{kind: kind, recordId: to, orderId: orderId, action: "renamed", changes: []fieldChange{{Field: "id", From: f, To: t}}}
}

// lineLabel names an item or delivery line: "Kaos Polo (L)", or just the
// name when it has no size.
func lineLabel(name string, size *string) string {
	if size != nil && strings.TrimSpace(*size) != "" {
		return strings.TrimSpace(name) + " (" + strings.TrimSpace(*size) + ")"
	}
	return strings.TrimSpace(name)
}

func strPtr(s string) *string { return &s }

// ── Reading it back ──

var historyKinds = map[string]bool{"order": true, "invoice": true, "delivery": true, "kas_bon": true, "bukti_kas": true}

const badHistoryMsg = "history is for an order, invoice, delivery, kas_bon or bukti_kas"

type historyEntry struct {
	Id       uint64          `json:"id"`
	Kind     string          `json:"kind"`
	RecordId string          `json:"record_id"`
	Action   string          `json:"action"`
	Subject  string          `json:"subject"`
	Changes  json.RawMessage `json:"changes"`
	UserId   uint            `json:"user_id"`
	UserName string          `json:"user_name"`
	At       time.Time       `json:"at"`
}

// GetHistory answers ?kind=order|invoice|delivery|kas_bon|bukti_kas&id=… with the record's
// changes, newest first: {"entries": [...], "more": bool}. An order's
// takes in its invoices and deliveries, but not their sums following the
// items (each item change would bring two of those, burying the change
// itself; they're on the invoice's own history). ?before=<entry id> reads
// on from an earlier answer; ?limit= (1–200, default 50) sets how many.
func GetHistory(c *gin.Context) {
	kind := c.Query("kind")
	id := strings.TrimSpace(c.Query("id"))
	if !historyKinds[kind] || id == "" || len(id) > 100 {
		c.JSON(http.StatusBadRequest, gin.H{"error": badHistoryMsg})
		return
	}
	limit := 50
	if s := c.Query("limit"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 200 {
			limit = n
		}
	}
	q := Connect().Model(&dto.ChangeLog{})
	if kind == "order" {
		q = q.Where("order_id = ? AND action <> ?", id, "recalculated")
	} else {
		q = q.Where("kind = ? AND record_id = ?", kind, id)
	}
	if s := c.Query("before"); s != "" {
		if n, err := strconv.ParseUint(s, 10, 64); err == nil {
			q = q.Where("id < ?", n)
		}
	}
	var rows []dto.ChangeLog
	if err := q.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		dbError(c, err)
		return
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	out := make([]historyEntry, len(rows))
	for i, r := range rows {
		changes := json.RawMessage(r.Changes)
		if !json.Valid(changes) {
			changes = json.RawMessage("[]")
		}
		out[i] = historyEntry{Id: r.Id, Kind: r.Kind, RecordId: r.RecordId, Action: r.Action, Subject: r.Subject,
			Changes: changes, UserId: r.UserId, UserName: r.UserName, At: r.At}
	}
	c.JSON(http.StatusOK, gin.H{"entries": out, "more": more})
}
