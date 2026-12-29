package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func GetBudgets(c *gin.Context) {
	var budgets []dto.Budget
	if err := Connect().Order("scope, category").Find(&budgets).Error; err != nil {
		dbError(c, err)
		return
	}
	c.JSON(http.StatusOK, budgets)
}

// PutBudget sets the monthly budget for a scope and category; an amount of 0
// removes it.
func PutBudget(c *gin.Context) {
	var b dto.Budget
	if err := c.ShouldBindBodyWithJSON(&b); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	b.Category = strings.TrimSpace(b.Category)
	if b.Scope != "production" && b.Scope != "operation" {
		c.JSON(http.StatusBadRequest, gin.H{"error": `scope must be "production" or "operation"`})
		return
	}
	if b.Amount < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A budget can't be negative"})
		return
	}
	db := Connect()
	if b.Amount == 0 {
		if err := db.Where("scope = ? AND category = ?", b.Scope, b.Category).Delete(&dto.Budget{}).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Delete failed"})
			return
		}
		c.Status(http.StatusNoContent)
		return
	}
	b.Id = 0
	err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "scope"}, {Name: "category"}},
		DoUpdates: clause.AssignmentColumns([]string{"amount"}),
	}).Create(&b).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Saving failed"})
		return
	}
	db.Where("scope = ? AND category = ?", b.Scope, b.Category).First(&b)
	c.JSON(http.StatusOK, b)
}

func GetRecurringCosts(c *gin.Context) {
	db := Connect()
	var costs []dto.RecurringCost
	if err := db.Order("category, description").Find(&costs).Error; err != nil {
		dbError(c, err)
		return
	}
	// A month whose line was deleted since isn't "added": the cost shows as
	// still to add (it said "all added" with the cost missing).
	for i := range costs {
		gone, err := recurringLineGone(db, costs[i])
		if err != nil {
			dbError(c, err)
			return
		}
		if gone {
			costs[i].LastPosted = ""
		}
	}
	c.JSON(http.StatusOK, costs)
}

// recurringLineGone says whether the Kas Bon line posted for a cost's last
// month is no longer there: no operation line in a Kas Bon dated that month
// with its category and description (any price, so an edited amount still
// counts). Lines carry no link to the cost they came from, so they're
// matched by what they say.
func recurringLineGone(db *gorm.DB, rc dto.RecurringCost) (bool, error) {
	if rc.LastPosted == "" {
		return false, nil
	}
	desc := rc.Description
	if desc == "" {
		desc = rc.Category
	}
	var n int64
	err := db.Table("operation_items AS oi").
		Joins("JOIN finance_headers AS h ON h.id = oi.header_id").
		Where("substr(h.date, 1, 7) = ? AND UPPER(TRIM(oi.category)) = UPPER(TRIM(?)) AND UPPER(TRIM(oi.description)) = UPPER(TRIM(?))", rc.LastPosted, rc.Category, desc).
		Count(&n).Error
	return n == 0, err
}

func PostRecurringCost(c *gin.Context) {
	var rc dto.RecurringCost
	if err := c.ShouldBindBodyWithJSON(&rc); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	rc.Id = 0
	if msg := checkRecurring(&rc); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	if err := Connect().Create(&rc).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database insert failed"})
		return
	}
	c.JSON(http.StatusCreated, rc)
}

func UpdateRecurringCost(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return
	}
	var raw map[string]json.RawMessage
	if err := c.ShouldBindBodyWithJSON(&raw); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	var body dto.RecurringCost
	if err := c.ShouldBindBodyWithJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	var rc dto.RecurringCost
	err = Connect().Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ?", id).First(&rc).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return batchError{http.StatusNotFound, "Recurring cost not found"}
			}
			return err
		}
		// Only what the editor changes, as sent. last_posted is set by
		// posting a month alone: the editor sends back the copy it loaded,
		// and one loaded before a month was posted would set it back, so
		// that month would get the cost twice.
		sent := func(k string) bool { _, ok := raw[k]; return ok }
		if sent("category") {
			rc.Category = body.Category
		}
		if sent("description") {
			rc.Description = body.Description
		}
		if sent("price") {
			rc.Price = body.Price
		}
		if sent("active") {
			rc.Active = body.Active
		}
		if msg := checkRecurring(&rc); msg != "" {
			return badBatch("%s", msg)
		}
		return tx.Model(&dto.RecurringCost{}).Where("id = ?", id).Updates(map[string]any{
			"category": rc.Category, "description": rc.Description, "price": rc.Price, "active": rc.Active,
		}).Error
	})
	if err != nil {
		answerTxError(c, err)
		return
	}
	c.JSON(http.StatusOK, rc)
}

func DeleteRecurringCost(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return
	}
	res := Connect().Where("id = ?", id).Delete(&dto.RecurringCost{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Delete failed"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recurring cost not found"})
		return
	}
	c.Status(http.StatusNoContent)
}

func checkRecurring(rc *dto.RecurringCost) string {
	rc.Category = strings.TrimSpace(rc.Category)
	rc.Description = strings.TrimSpace(rc.Description)
	switch {
	case rc.Category == "":
		return "A recurring cost needs a category"
	case rc.Price <= 0:
		return "A recurring cost needs a price"
	case rc.Price > maxAmount:
		// It's posted as an operation line, which can't be more.
		return badAmountMsg
	case rc.LastPosted != "" && !monthPattern.MatchString(rc.LastPosted):
		return "last_posted must look like 2026-10"
	}
	return ""
}

var monthPattern = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

type postRecurringRequest struct {
	Month    string `json:"month"`     // "2026-10"
	HeaderId string `json:"header_id"` // the new Kas Bon's ID
	Date     string `json:"date"`      // its date, in that month
	// The Kas Bon's description, in the app's language; "RECURRING COSTS
	// 2026-10" when not given.
	Description string `json:"description"`
}

// PostRecurringMonth adds one Kas Bon for the month holding a line for every
// active recurring cost not yet posted for it. Posting the same month again
// adds nothing.
func PostRecurringMonth(c *gin.Context) {
	var req postRecurringRequest
	if err := c.ShouldBindBodyWithJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	req.HeaderId = strings.TrimSpace(req.HeaderId)
	if refuseDocID(c, &req.HeaderId) {
		return
	}
	if !monthPattern.MatchString(req.Month) || req.HeaderId == "" || !strings.HasPrefix(req.Date, req.Month) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "month (2026-10), header_id and a date in that month are required"})
		return
	}
	var posted []dto.OperationItem
	err := connectAs(c).Transaction(func(tx *gorm.DB) error {
		var active []dto.RecurringCost
		if err := tx.Where("active = ? AND (last_posted = '' OR last_posted IS NULL OR last_posted <= ?)", true, req.Month).
			Order("category, description").Find(&active).Error; err != nil {
			return err
		}
		// Not posted for this month yet, or posted and its line deleted since.
		var due []dto.RecurringCost
		for _, rc := range active {
			if rc.LastPosted == req.Month {
				gone, err := recurringLineGone(tx, rc)
				if err != nil {
					return err
				}
				if !gone {
					continue
				}
			}
			due = append(due, rc)
		}
		if len(due) == 0 {
			return nil
		}
		var n int64
		if err := tx.Model(&dto.FinanceHeader{}).Where("id = ?", req.HeaderId).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return batchError{http.StatusConflict, fmt.Sprintf("Kas Bon %s already exists", req.HeaderId)}
		}
		desc := strings.TrimSpace(req.Description)
		if desc == "" || len(desc) > 200 {
			desc = "RECURRING COSTS " + req.Month
		}
		h := dto.FinanceHeader{Id: req.HeaderId, Date: req.Date, Description: desc}
		if err := tx.Create(&h).Error; err != nil {
			return err
		}
		if err := record(tx, change{kind: "kas_bon", recordId: h.Id, action: "created"}); err != nil {
			return err
		}
		for _, rc := range due {
			desc := rc.Description
			if desc == "" {
				desc = rc.Category
			}
			item := dto.OperationItem{HeaderId: h.Id, Category: rc.Category, Description: desc, Price: rc.Price}
			if err := tx.Omit("Header").Create(&item).Error; err != nil {
				return err
			}
			posted = append(posted, item)
			if err := tx.Model(&dto.RecurringCost{}).Where("id = ?", rc.Id).Update("last_posted", req.Month).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if be, ok := err.(batchError); ok {
		c.JSON(be.status, gin.H{"error": be.msg})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Posting failed"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"posted": posted})
}
