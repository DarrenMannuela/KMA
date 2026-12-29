package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ── Reminders ───────────────────────────────────────────────────────────────
//
// What the team writes down to follow up, on the dashboard. One list for
// everyone, with who wrote each and who ticked it off.

const (
	maxReminderText = 300
	// Ticked-off ones are listed this long, then only kept.
	reminderShownFor = 30 * 24 * time.Hour
)

// GetReminders lists what's still to do, soonest first (those without a day
// last), then what was ticked off lately, latest first.
func GetReminders(c *gin.Context) {
	reminders := []dto.Reminder{}
	err := Connect().
		Where("done_at IS NULL OR done_at >= ?", time.Now().UTC().Add(-reminderShownFor)).
		Order("done_at IS NOT NULL, done_at DESC, due IS NULL, due, id").
		Find(&reminders).Error
	if err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, reminders)
}

// checkReminder tidies the text, day and order in place and returns the
// message for one that can't be saved, or "".
func checkReminder(r *dto.Reminder) string {
	r.Text = strings.TrimSpace(r.Text)
	if r.Text == "" {
		return "A reminder needs a text"
	}
	if utf8.RuneCountInString(r.Text) > maxReminderText {
		return "A reminder can be up to 300 characters"
	}
	if r.Due != nil && *r.Due == "" {
		r.Due = nil
	}
	if r.Due != nil {
		if day, err := time.Parse("2006-01-02", *r.Due); err != nil || day.Year() < 2000 || day.Year() > 2100 {
			return "A reminder's day must look like 2026-12-31"
		}
	}
	if r.OrderId != nil && *r.OrderId == "" {
		r.OrderId = nil
	}
	return ""
}

// PostReminder adds one. Only its text, day and order are taken from the
// request; who and when are the server's to say.
func PostReminder(c *gin.Context) {
	var body dto.Reminder
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		bindError(c, err)
		return
	}
	r := dto.Reminder{Text: body.Text, Due: body.Due, OrderId: body.OrderId, CreatedAt: time.Now().UTC(), CreatedBy: actorOf(c).name}
	if msg := checkReminder(&r); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	if err := Connect().Omit(clause.Associations).Create(&r).Error; err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusCreated, r)
}

func reminderID(c *gin.Context) (uint64, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
	}
	return id, err == nil
}

const noReminderMsg = "Reminder not found"

// UpdateReminder changes only what's sent: text, due, order_id (null takes
// either off), and done, which ticks it off or puts it back. Ticking one
// that's ticked already keeps who did it first.
func UpdateReminder(c *gin.Context) {
	id, ok := reminderID(c)
	if !ok {
		return
	}
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		bindError(c, err)
		return
	}
	var body struct {
		Text    string  `json:"text"`
		Due     *string `json:"due"`
		OrderId *string `json:"order_id"`
		Done    bool    `json:"done"`
	}
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		bindError(c, err)
		return
	}
	var r dto.Reminder
	err := Connect().Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ?", id).First(&r).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return batchError{http.StatusNotFound, noReminderMsg}
			}
			return err
		}
		sent := func(k string) bool { _, ok := raw[k]; return ok }
		if sent("text") {
			r.Text = body.Text
		}
		if sent("due") {
			r.Due = body.Due
		}
		if sent("order_id") {
			r.OrderId = body.OrderId
		}
		if msg := checkReminder(&r); msg != "" {
			return badBatch("%s", msg)
		}
		if sent("done") {
			switch {
			case !body.Done:
				r.DoneAt, r.DoneBy = nil, ""
			case r.DoneAt == nil:
				now := time.Now().UTC()
				r.DoneAt, r.DoneBy = &now, actorOf(c).name
			}
		}
		return tx.Model(&dto.Reminder{}).Where("id = ?", id).Updates(map[string]any{
			"text": r.Text, "due": r.Due, "order_id": r.OrderId, "done_at": r.DoneAt, "done_by": r.DoneBy,
		}).Error
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusOK, r)
}

func DeleteReminder(c *gin.Context) {
	id, ok := reminderID(c)
	if !ok {
		return
	}
	deleteWithTrash(c, "reminder", c.Param("id"), noReminderMsg, func(tx *gorm.DB) (any, error) {
		var r dto.Reminder
		if err := tx.Where("id = ?", id).First(&r).Error; err != nil {
			return nil, err
		}
		return r, tx.Where("id = ?", id).Delete(&dto.Reminder{}).Error
	})
}

// restoreReminder puts a deleted one back, off its order if that's gone.
func restoreReminder(tx *gorm.DB, r dto.Reminder) error {
	if taken, err := exists(tx, &dto.Reminder{}, r.Id); err != nil || taken {
		if err != nil {
			return err
		}
		return restoreConflict{"This reminder is already back."}
	}
	if r.OrderId != nil {
		there, err := exists(tx, &dto.Orders{}, *r.OrderId)
		if err != nil {
			return err
		}
		if !there {
			r.OrderId = nil
		}
	}
	return insert(tx, []dto.Reminder{r})
}
