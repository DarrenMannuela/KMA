package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/DarrenMannuela/KMA/dto"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// FinanceBatch is a set of Kas Bon changes applied in one transaction: a whole
// new Kas Bon with its lines, rows pasted or imported from a spreadsheet, a
// bulk edit or delete, or the undo of any of these. Either all of it is
// saved or none of it.
type FinanceBatch struct {
	// NewHeaders must not exist yet (a new Kas Bon); Headers are created if
	// missing and otherwise left as they are (adding lines to a Kas Bon).
	NewHeaders       []dto.FinanceHeader  `json:"new_headers"`
	Headers          []dto.FinanceHeader  `json:"headers"`
	HeaderUpdate     []headerPatch        `json:"header_update"` // new date and/or description
	ProductionCreate []dto.ProductionItem `json:"production_create"`
	OperationCreate  []dto.OperationItem  `json:"operation_create"`
	ProductionUpdate []ItemPatch          `json:"production_update"`
	OperationUpdate  []ItemPatch          `json:"operation_update"`
	ProductionDelete []uint               `json:"production_delete"`
	OperationDelete  []uint               `json:"operation_delete"`
}

// ItemPatch changes some fields of one line; fields not listed keep their value.
// headerPatch changes a Kas Bon's or Bukti Kas's date and/or description:
// only the fields sent, so someone changing the date doesn't put back the
// description as it was when they opened the page.
type headerPatch struct {
	Id          string  `json:"id"`
	Date        *string `json:"date"`
	Description *string `json:"description"`
}

// updates is the columns to write; it refuses an emptied date.
func (h headerPatch) updates(kind string) (map[string]interface{}, error) {
	u := map[string]interface{}{}
	if h.Date != nil {
		if strings.TrimSpace(*h.Date) == "" {
			return nil, badBatch("%s %s needs a date", kind, h.Id)
		}
		u["date"] = *h.Date
	}
	if h.Description != nil {
		u["description"] = *h.Description
	}
	return u, nil
}

type ItemPatch struct {
	Id     uint                       `json:"id"`
	Fields map[string]json.RawMessage `json:"fields"`
}

// FinanceBatchResult has what was created, and every changed or deleted row
// as it was before, which is all a client needs to undo the batch.
type FinanceBatchResult struct {
	HeadersCreated    []dto.FinanceHeader  `json:"headers_created"`
	HeadersDeleted    []dto.FinanceHeader  `json:"headers_deleted"`
	HeadersBefore     []dto.FinanceHeader  `json:"headers_before"`
	Production        []dto.ProductionItem `json:"production"`
	Operation         []dto.OperationItem  `json:"operation"`
	ProductionBefore  []dto.ProductionItem `json:"production_before"`
	OperationBefore   []dto.OperationItem  `json:"operation_before"`
	ProductionDeleted []dto.ProductionItem `json:"production_deleted"`
	OperationDeleted  []dto.OperationItem  `json:"operation_deleted"`
}

// maxBatch keeps one request to a size SQLite writes in well under a second.
const maxBatch = 2000

// The fields a patch may change, with the type each must decode as.
var productionFields = map[string]func() interface{}{
	"header_id": func() interface{} { return new(string) }, "material_name": func() interface{} { return new(string) },
	"price": func() interface{} { return new(int64) }, "si_unit": func() interface{} { return new(string) },
	"amount": func() interface{} { return new(float64) }, "supplier_id": func() interface{} { return new(int) },
	"order_id": func() interface{} { return new(*string) },
}

var operationFields = map[string]func() interface{}{
	"header_id": func() interface{} { return new(string) }, "category": func() interface{} { return new(string) },
	"description": func() interface{} { return new(string) }, "price": func() interface{} { return new(int64) },
	"order_id": func() interface{} { return new(*string) },
}

type batchError struct {
	status int
	msg    string
}

func (e batchError) Error() string { return e.msg }

func badBatch(format string, a ...interface{}) error {
	return batchError{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

func PostFinanceBatch(c *gin.Context) {
	var b FinanceBatch
	if err := c.ShouldBindBodyWithJSON(&b); err != nil {
		bindError(c, err)
		return
	}
	size := len(b.NewHeaders) + len(b.Headers) + len(b.HeaderUpdate) + len(b.ProductionCreate) + len(b.OperationCreate) +
		len(b.ProductionUpdate) + len(b.OperationUpdate) + len(b.ProductionDelete) + len(b.OperationDelete)
	if size == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Nothing to save"})
		return
	}
	if size > maxBatch {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Too many changes at once (%d, at most %d)", size, maxBatch)})
		return
	}

	res := FinanceBatchResult{}
	err := connectAs(c).Transaction(func(tx *gorm.DB) error {
		if err := applyBatch(tx, &b, &res); err != nil {
			return err
		}
		return recordFinanceBatch(tx, &res)
	})
	var be batchError
	switch {
	case errors.As(err, &be):
		c.JSON(be.status, gin.H{"error": be.msg})
	case err != nil:
		dbError(c, err)
	default:
		c.JSON(http.StatusOK, res)
	}
}

func applyBatch(tx *gorm.DB, b *FinanceBatch, res *FinanceBatchResult) error {
	touched := map[string]bool{} // headers that lost a line
	// A pasted or imported sheet has hundreds of lines under a few Kas Bons
	// and suppliers: each is looked up once, not once per line.
	needHeader, needSupplier, needOrder := cachedCheck(needHeader), cachedCheck(needSupplier), cachedCheck(needOrder)
	for _, h := range b.NewHeaders {
		if err := createHeader(tx, h, true, res); err != nil {
			return err
		}
	}
	for _, h := range b.Headers {
		if err := createHeader(tx, h, false, res); err != nil {
			return err
		}
	}

	for _, h := range b.HeaderUpdate {
		var before dto.FinanceHeader
		if err := tx.Where("id = ?", h.Id).First(&before).Error; err != nil {
			return batchError{http.StatusNotFound, fmt.Sprintf("Kas Bon %s not found", h.Id)}
		}
		u, err := h.updates("Kas Bon")
		if err != nil {
			return err
		}
		if len(u) > 0 {
			if err := tx.Model(&dto.FinanceHeader{}).Where("id = ?", h.Id).Updates(u).Error; err != nil {
				return err
			}
		}
		res.HeadersBefore = append(res.HeadersBefore, before)
	}

	for _, item := range b.ProductionCreate {
		if err := needHeader(tx, item.HeaderId); err != nil {
			return err
		}
		if err := needSupplier(tx, item.SupplierId); err != nil {
			return err
		}
		if msg := lineError(&item); msg != "" {
			return badBatch("%s", msg)
		}
		if err := needOrder(tx, orderRef(item.OrderId)); err != nil {
			return err
		}
		item.Header, item.Supplier = dto.FinanceHeader{}, dto.Supplier{}
		if err := tx.Omit("Header", "Supplier").Create(&item).Error; err != nil {
			return err
		}
		res.Production = append(res.Production, item)
	}
	for _, item := range b.OperationCreate {
		if err := needHeader(tx, item.HeaderId); err != nil {
			return err
		}
		if msg := lineError(&item); msg != "" {
			return badBatch("%s", msg)
		}
		if err := needOrder(tx, orderRef(item.OrderId)); err != nil {
			return err
		}
		item.Header = dto.FinanceHeader{}
		if err := tx.Omit("Header").Create(&item).Error; err != nil {
			return err
		}
		res.Operation = append(res.Operation, item)
	}

	for _, p := range b.ProductionUpdate {
		var before dto.ProductionItem
		if err := tx.Where("id = ?", p.Id).First(&before).Error; err != nil {
			return batchError{http.StatusNotFound, fmt.Sprintf("Production line %d not found", p.Id)}
		}
		if err := patchItem(tx, &dto.ProductionItem{}, p, productionFields, needHeader, needOrder); err != nil {
			return err
		}
		res.ProductionBefore = append(res.ProductionBefore, before)
	}
	for _, p := range b.OperationUpdate {
		var before dto.OperationItem
		if err := tx.Where("id = ?", p.Id).First(&before).Error; err != nil {
			return batchError{http.StatusNotFound, fmt.Sprintf("Operation line %d not found", p.Id)}
		}
		if err := patchItem(tx, &dto.OperationItem{}, p, operationFields, needHeader, needOrder); err != nil {
			return err
		}
		res.OperationBefore = append(res.OperationBefore, before)
	}

	if len(b.ProductionDelete) > 0 {
		var gone []dto.ProductionItem
		if err := tx.Where("id IN ?", b.ProductionDelete).Find(&gone).Error; err != nil {
			return err
		}
		if err := tx.Where("id IN ?", b.ProductionDelete).Delete(&dto.ProductionItem{}).Error; err != nil {
			return err
		}
		for _, item := range gone {
			touched[item.HeaderId] = true
		}
		res.ProductionDeleted = gone
	}
	if len(b.OperationDelete) > 0 {
		var gone []dto.OperationItem
		if err := tx.Where("id IN ?", b.OperationDelete).Find(&gone).Error; err != nil {
			return err
		}
		if err := tx.Where("id IN ?", b.OperationDelete).Delete(&dto.OperationItem{}).Error; err != nil {
			return err
		}
		for _, item := range gone {
			touched[item.HeaderId] = true
		}
		res.OperationDeleted = gone
	}

	// A Kas Bon left with no lines on either side is removed with its last
	// line — but only when this request explicitly deleted that last line
	// (touched is only populated by the delete loops above, never by a
	// reparent). A header emptied by moving its last line elsewhere is left
	// alone: it may look empty only because an unrelated, separate request
	// already moved its other lines out, and auto-deleting it there could
	// destroy a header this request never touched (e.g. during a replayed
	// undo of an earlier move).
	for id := range touched {
		// A failed count must not read as "empty" and delete a Kas Bon
		// that still has lines.
		var n int64
		if err := tx.Model(&dto.ProductionItem{}).Where("header_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if err := tx.Model(&dto.OperationItem{}).Where("header_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		var h dto.FinanceHeader
		if tx.Where("id = ?", id).First(&h).Error != nil {
			continue
		}
		if err := tx.Where("id = ?", id).Delete(&dto.FinanceHeader{}).Error; err != nil {
			return err
		}
		res.HeadersDeleted = append(res.HeadersDeleted, h)
	}
	return nil
}

func createHeader(tx *gorm.DB, h dto.FinanceHeader, mustBeNew bool, res *FinanceBatchResult) error {
	h.Id = strings.TrimSpace(h.Id)
	if h.Id == "" {
		return badBatch("A Kas Bon needs an ID")
	}
	if msg := docIDError(h.Id); msg != "" {
		return badBatch("%s", msg)
	}
	var existing dto.FinanceHeader
	if tx.Where("id = ?", h.Id).First(&existing).Error == nil {
		if mustBeNew {
			return batchError{http.StatusConflict, fmt.Sprintf("Kas Bon %s already exists", h.Id)}
		}
		return nil
	}
	if h.Date == "" {
		return badBatch("Kas Bon %s needs a date", h.Id)
	}
	if err := tx.Create(&h).Error; err != nil {
		return err
	}
	res.HeadersCreated = append(res.HeadersCreated, h)
	return nil
}

func needHeader(tx *gorm.DB, id string) error {
	if id == "" {
		return badBatch("Every line needs a Kas Bon ID")
	}
	var n int64
	if err := tx.Model(&dto.FinanceHeader{}).Where("id = ?", id).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return badBatch("Kas Bon %s doesn't exist", id)
	}
	return nil
}

// patchItem applies the allowed fields of p to one row of model's table.
// needHeaderFn must check the header table model's own header_id actually
// refers to (Kas Bon vs Bukti Kas have separate, non-interchangeable
// header tables).
func patchItem(tx *gorm.DB, model interface{}, p ItemPatch, allowed map[string]func() interface{}, needHeaderFn func(*gorm.DB, string) error, needOrderFn func(*gorm.DB, string) error) error {
	updates := map[string]interface{}{}
	for k, raw := range p.Fields {
		mk, ok := allowed[k]
		if !ok {
			return badBatch("Field %q can't be changed", k)
		}
		v := mk()
		if err := json.Unmarshal(raw, v); err != nil {
			return badBatch("Field %q: %v", k, err)
		}
		switch val := v.(type) {
		case *string:
			updates[k] = *val
		case *int64:
			updates[k] = *val
		case *int:
			updates[k] = *val
		case *float64:
			updates[k] = *val
		case **string:
			updates[k] = *val
		}
	}
	if len(updates) == 0 {
		return nil
	}
	if msg := patchValueError(model, updates); msg != "" {
		return badBatch("%s", msg)
	}
	if id, ok := updates["header_id"].(string); ok {
		if err := needHeaderFn(tx, id); err != nil {
			return err
		}
	}
	if id, ok := updates["supplier_id"].(int); ok {
		if err := needSupplier(tx, id); err != nil {
			return err
		}
	}
	if id, ok := updates["order_id"].(*string); ok {
		if err := needOrderFn(tx, orderRef(id)); err != nil {
			return err
		}
	}
	return tx.Model(model).Where("id = ?", p.Id).Updates(updates).Error
}

// orderRef is a line's order id, "" for none.
func orderRef(id *string) string {
	if id == nil {
		return ""
	}
	return strings.TrimSpace(*id)
}

// needOrder refuses a line linked to an order that isn't there (deleted
// while the Kas Bon was open). Cost lines link an order without a foreign
// key, so nothing else would catch it. No order is fine.
func needOrder(tx *gorm.DB, id string) error {
	if id == "" {
		return nil
	}
	ok, err := exists(tx, &dto.Orders{}, id)
	if err != nil {
		return err
	}
	if !ok {
		return badBatch("Order %s doesn't exist", id)
	}
	return nil
}

// cachedCheck remembers which ids a check has already passed within one
// batch (one transaction, so they can't disappear in between).
func cachedCheck[K comparable](check func(*gorm.DB, K) error) func(*gorm.DB, K) error {
	ok := map[K]bool{}
	return func(tx *gorm.DB, id K) error {
		if ok[id] {
			return nil
		}
		if err := check(tx, id); err != nil {
			return err
		}
		ok[id] = true
		return nil
	}
}

func needSupplier(tx *gorm.DB, id int) error {
	var n int64
	if err := tx.Model(&dto.Supplier{}).Where("id = ?", id).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return badBatch("Pick a supplier for every production line (supplier %d doesn't exist)", id)
	}
	return nil
}
