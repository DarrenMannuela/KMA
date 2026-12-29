package handler

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func getID(c *gin.Context) string {
	return strings.TrimPrefix(c.Param("id"), "/")
}

// dbError logs the real database error and answers with a generic message,
// so internal table/column/constraint names never reach the client.
func dbError(c *gin.Context, err error) {
	log.Printf("db error: %v", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "A database error occurred"})
}

// bindError logs the real bind error and answers with a generic message,
// so internal Go struct/field names never reach the client.
func bindError(c *gin.Context, err error) {
	log.Printf("bind error: %v", err)
	c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
}

// isUniqueViolation says whether err is SQLite refusing a duplicate key (a
// primary key or a unique index), as opposed to any other failure.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "PRIMARY KEY constraint failed")
}

// isForeignKeyViolation says whether err is SQLite refusing a link to a row
// that doesn't exist (an order's client, a line's Kas Bon…).
func isForeignKeyViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

// createError answers a failed insert: 409 with dupMsg for a duplicate key,
// 400 for a link to something that doesn't exist, 500 otherwise. Before,
// every failure read as "already exists", which sent people hunting for a
// duplicate that wasn't there.
func createError(c *gin.Context, err error, dupMsg string) {
	switch {
	case isUniqueViolation(err):
		c.JSON(http.StatusConflict, gin.H{"error": dupMsg})
	case isForeignKeyViolation(err):
		log.Printf("create refused, missing link: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": missingLinkMsg})
	default:
		dbError(c, err)
	}
}

const missingLinkMsg = "It points at a record that no longer exists. Refresh the page and try again."

// changedElsewhereMsg answers a save whose record someone else renamed or
// deleted after this person opened it.
const changedElsewhereMsg = "Someone else renamed or deleted this in the meantime. Refresh the page and try again."

var errChangedElsewhere = batchError{http.StatusConflict, changedElsewhereMsg}

// answerTxError answers an error from a write transaction: a batchError or
// a cancelled order with its own status and message, a link to something
// that doesn't exist as 400, anything else as a database error.
func answerTxError(c *gin.Context, err error) {
	var be batchError
	var ce cancelledOrderError
	switch {
	case errors.As(err, &be):
		c.JSON(be.status, gin.H{"error": be.msg})
	case errors.As(err, &ce):
		c.JSON(http.StatusConflict, gin.H{"error": ce.Error()})
	default:
		writeError(c, err, "A database error occurred")
	}
}

// writeError answers a failed insert or update that has no duplicate to
// report: 400 for a link to something that doesn't exist (a line saved
// under a Kas Bon someone just deleted, a contact for a removed client),
// otherwise 500 with the same message as before. A missing link used to be
// a 500 too, which read as "the server broke" rather than "refresh".
func writeError(c *gin.Context, err error, msg string) {
	if isForeignKeyViolation(err) {
		log.Printf("write refused, missing link: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": missingLinkMsg})
		return
	}
	log.Printf("write failed: %v", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": msg})
}

// ── Guard rails on what people type ─────────────────────────────────────────

// A document number (order, invoice, delivery, Kas Bon, Bukti Kas) goes into
// web addresses and file names, so it keeps to characters that survive both:
// a "%" in one made its page impossible to open, since the address decoded
// it twice. Every number KMA has used fits ("001/KMA/26", "DUMMY-INV-02/KMA/26").
var docIDPattern = regexp.MustCompile(`^[A-Za-z0-9./_()-]([A-Za-z0-9 ./_()-]*[A-Za-z0-9./_()-])?$`)

const maxDocIDLen = 40

const badDocIDMsg = "A document number can only use letters, digits, spaces and . / _ ( ) -, up to 40 characters"

// docIDError is the message to show for an unusable document number, or "".
func docIDError(id string) string {
	if len(id) == 0 || len(id) > maxDocIDLen || !docIDPattern.MatchString(id) {
		return badDocIDMsg
	}
	return ""
}

// refuseDocID trims the number in place (a stray space is the usual slip),
// then answers 400 for an unusable one and reports whether it did.
func refuseDocID(c *gin.Context, id *string) bool {
	*id = strings.TrimSpace(*id)
	if msg := docIDError(*id); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return true
	}
	return false
}

// Limits that keep every sum exact in the browser (JavaScript counts
// exactly only up to 9 007 199 254 740 991) and catch a slip of the
// keyboard before it reaches an invoice: an item's price times its
// quantity stays under 10^15.
const (
	maxQty       = 1_000_000
	maxUnitPrice = 1_000_000_000   // Rp 1 miliar a piece or a metre
	maxAmount    = 100_000_000_000 // Rp 100 miliar on one cost or receipt line
)

const (
	badQtyMsg     = "Quantity must be between 1 and 1,000,000"
	badMeasureMsg = "Quantity must be more than 0 and at most 1,000,000"
	badPriceMsg   = "Price must be between 0 and 1,000,000,000"
	badAmountMsg  = "Amount must be between 0 and 100,000,000,000"
	badMoneyMsg   = "Down payment and discount must be between 0 and 100,000,000,000"
)

// firstError is the first non-empty message.
func firstError(msgs ...string) string {
	for _, m := range msgs {
		if m != "" {
			return m
		}
	}
	return ""
}

func qtyError(n int) string {
	if n < 1 || n > maxQty {
		return badQtyMsg
	}
	return ""
}

func measureError(n float64) string {
	if !(n > 0) || n > maxQty {
		return badMeasureMsg
	}
	return ""
}

func priceError(n int64) string {
	if n < 0 || n > maxUnitPrice {
		return badPriceMsg
	}
	return ""
}

func amountError(n int64) string {
	if n < 0 || n > maxAmount {
		return badAmountMsg
	}
	return ""
}

// invoiceTypeError is the message for an invoice type other than DP or
// Pelunasan (a full invoice is a DP of 0), or "".
func invoiceTypeError(typ string) string {
	if typ != "dp" && typ != "pelunasan" {
		return "Invoice type must be DP or Pelunasan"
	}
	return ""
}

// invoiceStatusError: an invoice is set unpaid or paid; "cancelled" comes
// only with its order (UpdateOrders), which is what brings it back too.
func invoiceStatusError(status string) string {
	if status != "unpaid" && status != "paid" {
		return "Invoice status must be unpaid or paid"
	}
	return ""
}

// invoiceMoneyError checks an invoice's down payment and discount, when sent.
func invoiceMoneyError(downPayment, discount *int64) string {
	for _, v := range []*int64{downPayment, discount} {
		if v != nil && (*v < 0 || *v > maxAmount) {
			return badMoneyMsg
		}
	}
	return ""
}

// lineError checks a Kas Bon or Bukti Kas line's numbers: a production line
// is a quantity at a unit price, an operation or Bukti Kas line one amount.
func lineError(line any) string {
	switch l := line.(type) {
	case *dto.ProductionItem:
		return firstError(measureError(l.Amount), priceError(l.Price))
	case *dto.OperationItem:
		return amountError(l.Price)
	case *dto.BuktiKasItem:
		return amountError(l.Price)
	}
	return ""
}

// patchValueError checks the price and amount a patch would set on a line
// of the given model.
func patchValueError(model any, updates map[string]interface{}) string {
	_, production := model.(*dto.ProductionItem)
	if p, ok := updates["price"].(int64); ok {
		if production {
			if msg := priceError(p); msg != "" {
				return msg
			}
		} else if msg := amountError(p); msg != "" {
			return msg
		}
	}
	if a, ok := updates["amount"].(float64); ok && production {
		return measureError(a)
	}
	return ""
}

// optional is a nullable column of a unique index and the value a row would
// have there.
type optional struct {
	col string
	val *string
}

// duplicateRow says whether a row of model other than exceptId has these
// values, none (NULL) and "" being the same in an optional column. The
// unique indexes on catalogue rows can't say it when such a column is
// empty: SQLite lets any number of NULLs into a unique index, so the same
// design with no size, or material with no brand, went in twice. Run it in
// the transaction that writes the row, so two saves at once can't both pass.
func duplicateRow(tx *gorm.DB, model any, exceptId uint64, equal map[string]any, opts ...optional) (bool, error) {
	q := tx.Model(model).Where("id <> ?", exceptId)
	for col, v := range equal {
		q = q.Where(col+" = ?", v)
	}
	for _, o := range opts {
		v := ""
		if o.val != nil {
			v = *o.val
		}
		q = q.Where("COALESCE("+o.col+", '') = ?", v)
	}
	var n int64
	err := q.Count(&n).Error
	return n > 0, err
}

// answerSaveError answers a catalogue save's transaction error: a duplicate
// the index caught as 409 dupMsg, the rest as answerTxError does.
func answerSaveError(c *gin.Context, err error, dupMsg string) {
	if isUniqueViolation(err) {
		c.JSON(http.StatusConflict, gin.H{"error": dupMsg})
		return
	}
	answerTxError(c, err)
}
