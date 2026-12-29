package handler

import (
	"encoding/json"
	"strconv"

	"github.com/DarrenMannuela/KMA/dto"
	"gorm.io/gorm"
)

// ── Who entered a Kas Bon or Bukti Kas ──────────────────────────────────────
//
// Both are saved in batches, so their history is written once at the end of
// one, from its result: what was created, and every changed or deleted row
// as it was before. A new Kas Bon is one entry ("Rina made this Kas Bon"),
// not one per line; lines added, changed or removed afterwards say which.

// More lines than this added to one Kas Bon at once (a pasted or imported
// sheet) are one entry with their number: the lines themselves are there to
// see. Lines changed or removed are always listed, as what they were isn't.
const maxLinesListed = 10

// ledgerLine is one line of either kind, as the history describes it.
type ledgerLine struct {
	id     uint
	header string
	name   string
	row    any
}

// The columns shown for a line added or removed, and compared for one
// changed (its name says so itself when it's added or removed).
var (
	productionShown  = []string{"amount", "si_unit", "price", "supplier_id", "order_id"}
	operationShown   = []string{"category", "price", "order_id"}
	buktiKasShown    = []string{"price", "order_id", "invoice_id"}
	productionEdited = append([]string{"material_name"}, productionShown...)
	operationEdited  = append([]string{"description"}, operationShown...)
	buktiKasEdited   = append([]string{"description"}, buktiKasShown...)
)

func productionLines(rows []dto.ProductionItem) []ledgerLine {
	out := make([]ledgerLine, len(rows))
	for i, r := range rows {
		out[i] = ledgerLine{r.Id, r.HeaderId, r.MaterialName, r}
	}
	return out
}

func operationLines(rows []dto.OperationItem) []ledgerLine {
	out := make([]ledgerLine, len(rows))
	for i, r := range rows {
		name := r.Description
		if name == "" {
			name = r.Category
		}
		out[i] = ledgerLine{r.Id, r.HeaderId, name, r}
	}
	return out
}

func buktiKasLines(rows []dto.BuktiKasItem) []ledgerLine {
	out := make([]ledgerLine, len(rows))
	for i, r := range rows {
		out[i] = ledgerLine{r.Id, r.HeaderId, r.Description, r}
	}
	return out
}

// ledgerChanges is what a batch did to one sort of line.
type ledgerChanges struct {
	created, before, after, deleted []ledgerLine
	shown, edited                   []string
	// Its price is the line's whole amount, not one per unit: "money".
	whole bool
}

// ledgerWriter writes a batch's entries for one kind of document.
type ledgerWriter struct {
	tx   *gorm.DB
	kind string
	// Documents made or deleted by this batch: their lines aren't listed.
	made, gone map[string]bool
	suppliers  map[string]json.RawMessage
}

// recordFinanceBatch writes a Kas Bon batch to the history.
func recordFinanceBatch(tx *gorm.DB, res *FinanceBatchResult) error {
	w := ledgerWriter{tx: tx, kind: "kas_bon", made: map[string]bool{}, gone: map[string]bool{}, suppliers: map[string]json.RawMessage{}}
	for _, h := range res.HeadersCreated {
		w.made[h.Id] = true
	}
	var production []dto.ProductionItem
	if err := rowsNow(tx, productionLines(res.ProductionBefore), &production); err != nil {
		return err
	}
	var operation []dto.OperationItem
	if err := rowsNow(tx, operationLines(res.OperationBefore), &operation); err != nil {
		return err
	}
	total := map[string]int64{}
	for _, l := range res.ProductionDeleted {
		total[l.HeaderId] += int64(float64(l.Price)*l.Amount + 0.5)
	}
	for _, l := range res.OperationDeleted {
		total[l.HeaderId] += l.Price
	}
	for _, h := range res.HeadersCreated {
		if err := w.created(h.Id); err != nil {
			return err
		}
	}
	for _, before := range res.HeadersBefore {
		var after dto.FinanceHeader
		if err := tx.Where("id = ?", before.Id).Limit(1).Find(&after).Error; err != nil {
			return err
		}
		if err := w.headerEdited(before.Id, after.Id, before, after); err != nil {
			return err
		}
	}
	for _, h := range res.HeadersDeleted {
		if err := w.deleted(h.Id, valuesOf(h, false, "date", "description"), total[h.Id]); err != nil {
			return err
		}
	}
	if err := w.lines(ledgerChanges{productionLines(res.Production), productionLines(res.ProductionBefore), productionLines(production),
		productionLines(res.ProductionDeleted), productionShown, productionEdited, false}); err != nil {
		return err
	}
	return w.lines(ledgerChanges{operationLines(res.Operation), operationLines(res.OperationBefore), operationLines(operation),
		operationLines(res.OperationDeleted), operationShown, operationEdited, true})
}

// recordBuktiKasBatch writes a Bukti Kas batch to the history.
func recordBuktiKasBatch(tx *gorm.DB, res *BuktiKasBatchResult) error {
	w := ledgerWriter{tx: tx, kind: "bukti_kas", made: map[string]bool{}, gone: map[string]bool{}, suppliers: map[string]json.RawMessage{}}
	for _, h := range res.HeadersCreated {
		w.made[h.Id] = true
	}
	var after []dto.BuktiKasItem
	if err := rowsNow(tx, buktiKasLines(res.ItemsBefore), &after); err != nil {
		return err
	}
	total := map[string]int64{}
	for _, l := range res.ItemsDeleted {
		total[l.HeaderId] += l.Price
	}
	for _, h := range res.HeadersCreated {
		if err := w.created(h.Id); err != nil {
			return err
		}
	}
	for _, before := range res.HeadersBefore {
		var now dto.BuktiKasHeader
		if err := tx.Where("id = ?", before.Id).Limit(1).Find(&now).Error; err != nil {
			return err
		}
		if err := w.headerEdited(before.Id, now.Id, before, now); err != nil {
			return err
		}
	}
	for _, h := range res.HeadersDeleted {
		if err := w.deleted(h.Id, valuesOf(h, false, "date", "description"), total[h.Id]); err != nil {
			return err
		}
	}
	return w.lines(ledgerChanges{buktiKasLines(res.Items), buktiKasLines(res.ItemsBefore), buktiKasLines(after),
		buktiKasLines(res.ItemsDeleted), buktiKasShown, buktiKasEdited, true})
}

// rowsNow reads the lines a batch changed as they are after it.
func rowsNow(tx *gorm.DB, before []ledgerLine, into any) error {
	if len(before) == 0 {
		return nil
	}
	ids := make([]uint, len(before))
	for i, l := range before {
		ids[i] = l.id
	}
	return tx.Where("id IN ?", ids).Find(into).Error
}

func (w ledgerWriter) created(id string) error {
	return record(w.tx, change{kind: w.kind, recordId: id, action: "created"})
}

func (w ledgerWriter) headerEdited(id, idNow string, before, after any) error {
	if w.made[id] || idNow == "" { // made, or gone, in this same batch
		return nil
	}
	return record(w.tx, change{kind: w.kind, recordId: id, action: "updated", changes: changedFields(before, after, "date", "description")})
}

func (w ledgerWriter) deleted(id string, was []fieldChange, total int64) error {
	w.gone[id] = true
	b, err := json.Marshal(total)
	if err != nil {
		return err
	}
	return record(w.tx, change{kind: w.kind, recordId: id, action: "deleted",
		changes: append(was, fieldChange{Field: "total", From: b, To: json.RawMessage("null")})})
}

func (w ledgerWriter) lines(c ledgerChanges) error {
	added := map[string][]ledgerLine{}
	order := []string{}
	add := func(l ledgerLine) {
		if w.made[l.header] {
			return
		}
		if _, ok := added[l.header]; !ok {
			order = append(order, l.header)
		}
		added[l.header] = append(added[l.header], l)
	}
	remove := func(l ledgerLine) error {
		if w.gone[l.header] {
			return nil
		}
		changes, err := w.named(valuesOf(l.row, false, c.shown...), c.whole)
		if err != nil {
			return err
		}
		return record(w.tx, change{kind: w.kind, recordId: l.header, action: "line_removed", subject: l.name, changes: changes})
	}

	now := map[uint]ledgerLine{}
	for _, l := range c.after {
		now[l.id] = l
	}
	seen := map[uint]bool{} // a line changed twice in one batch: from its first state to its last
	for _, before := range c.before {
		after, ok := now[before.id]
		if !ok || seen[before.id] {
			continue
		}
		seen[before.id] = true
		if after.header != before.header { // moved to another one
			if err := remove(before); err != nil {
				return err
			}
			add(after)
			continue
		}
		if w.made[after.header] {
			continue
		}
		changes, err := w.named(changedFields(before.row, after.row, c.edited...), c.whole)
		if err != nil {
			return err
		}
		// distinct: two lines of a Kas Bon can have the same name, and one's
		// change mustn't be folded into the other's.
		if err := record(w.tx, change{kind: w.kind, recordId: after.header, action: "line_changed", subject: after.name, changes: changes, distinct: true}); err != nil {
			return err
		}
	}
	for _, l := range c.deleted {
		if err := remove(l); err != nil {
			return err
		}
	}
	for _, l := range c.created {
		add(l)
	}
	for _, id := range order {
		if len(added[id]) > maxLinesListed {
			if err := record(w.tx, change{kind: w.kind, recordId: id, action: "lines_added", subject: strconv.Itoa(len(added[id]))}); err != nil {
				return err
			}
			continue
		}
		for _, l := range added[id] {
			changes, err := w.named(valuesOf(l.row, true, c.shown...), c.whole)
			if err != nil {
				return err
			}
			if err := record(w.tx, change{kind: w.kind, recordId: id, action: "line_added", subject: l.name, changes: changes}); err != nil {
				return err
			}
		}
	}
	return nil
}

// named shows a supplier by name instead of its number, kept as it was when
// the change was made; drops an order or invoice of "" (none); and calls
// the price of a cost or cash line "money".
func (w ledgerWriter) named(changes []fieldChange, whole bool) ([]fieldChange, error) {
	out := changes[:0]
	for _, f := range changes {
		if string(f.From) == `""` {
			f.From = json.RawMessage("null")
		}
		if string(f.To) == `""` {
			f.To = json.RawMessage("null")
		}
		if f.Field == "supplier_id" {
			from, err := w.supplier(f.From)
			if err != nil {
				return nil, err
			}
			to, err := w.supplier(f.To)
			if err != nil {
				return nil, err
			}
			f = fieldChange{Field: "supplier", From: from, To: to}
		}
		if string(f.From) == string(f.To) {
			continue
		}
		if whole && f.Field == "price" {
			f.Field = "money"
		}
		out = append(out, f)
	}
	return out, nil
}

func (w ledgerWriter) supplier(raw json.RawMessage) (json.RawMessage, error) {
	key := string(raw)
	if key == "null" || key == "0" {
		return json.RawMessage("null"), nil
	}
	if b, ok := w.suppliers[key]; ok {
		return b, nil
	}
	var names []string
	if err := w.tx.Model(&dto.Supplier{}).Where("id = ?", key).Pluck("supplier_name", &names).Error; err != nil {
		return nil, err
	}
	name := "#" + key
	if len(names) > 0 && names[0] != "" {
		name = names[0]
	}
	b, err := json.Marshal(name)
	if err != nil {
		return nil, err
	}
	w.suppliers[key] = b
	return b, nil
}
