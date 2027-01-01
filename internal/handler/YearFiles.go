package handler

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// The yearly files. When a year is over, its records are written to a folder
// of its own, for the bookkeeping and to look things up without the app:
//
//	arsip/2026/Excel/KMA-2026-Produksi.xlsx   one file per kind of record
//	arsip/2026/CSV/KMA-2026-Produksi.csv      the same, for other programs
//	arsip/2026/KMA-2026-Database.sqlite       the whole database as it was
//
// Nothing leaves the live database: the app shows every year from it (see the
// year switch on its lists), and an unpaid invoice or an unfinished order
// carries on into the new year.

// YearFilesDir is where they go, next to db_data and uploads.
const YearFilesDir = "./arsip"

// jakarta is the clock the business runs on. A day is stored as the moment it
// starts there: 1 January 2027 is 2026-12-31 17:00 UTC, so the year can't be
// read off what's stored. (A fixed offset: Jakarta has no summer time, and the
// container has no time zone files.)
var jakarta = time.FixedZone("WIB", 7*60*60)

// KeepYearFiles makes the files at start, and on the first hour of every new
// day after that: a Mac that slept through New Year catches up once it's on.
func KeepYearFiles(stop <-chan struct{}) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for done := ""; ; {
		if now := time.Now().In(jakarta); now.Format("2006-01-02") != done {
			if err := MakeYearFiles(YearFilesDir, now); err != nil {
				log.Printf("Yearly files: %v (trying again in an hour)", err)
			} else {
				done = now.Format("2006-01-02")
			}
		}
		select {
		case <-stop:
			return
		case <-t.C:
		}
	}
}

// MakeYearFiles writes the files of every finished year that has records and
// no folder yet. Through January last year's are kept up to date too, since
// December's Kas Bons and payments are often entered then; after that they
// stay as they are.
func MakeYearFiles(dir string, now time.Time) error {
	now = now.In(jakarta)
	last := now.Year() - 1
	settling := now.Month() == time.January
	if !settling && hasYearFiles(dir, last) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Everything is read from one copy of the database, so the files agree
	// with each other and with the copy beside them.
	work := filepath.Join(dir, ".sedang-dibuat")
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	if err := os.Mkdir(work, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(work)
	snapshot := filepath.Join(work, "db.sqlite")
	if err := Connect().Exec("VACUUM INTO ?", snapshot).Error; err != nil {
		return err
	}
	years, err := readYears(snapshot)
	if err != nil {
		return err
	}
	for year, sheets := range years {
		if year > last {
			continue
		}
		have := hasYearFiles(dir, year)
		if have && !(settling && year == last) {
			continue
		}
		if have {
			same, before, after := compareYear(dir, year, sheets)
			if same {
				continue
			}
			// Far fewer records than the files hold isn't a correction but
			// a database that lost them (it was found empty once): the
			// files are then worth more than what would replace them.
			if after*2 < before {
				log.Printf("Yearly files: %d kept as it was, the database now has %d of its %d lines", year, after, before)
				continue
			}
		}
		if err := writeYear(dir, work, snapshot, year, sheets); err != nil {
			return fmt.Errorf("%d: %w", year, err)
		}
		log.Printf("Yearly files: %d written to %s", year, filepath.Join(dir, strconv.Itoa(year)))
	}
	return nil
}

// yearSheet is one kind of record in one year: a file as Excel and as CSV.
type yearSheet struct {
	name string
	cols []sheetCol
	rows [][]any
}

func yearFile(year int, name, ext string) string {
	return fmt.Sprintf("KMA-%d-%s.%s", year, name, ext)
}

// The database goes in last, so a folder that has it is complete.
func yearDatabase(dir string, year int) string {
	return filepath.Join(dir, strconv.Itoa(year), yearFile(year, "Database", "sqlite"))
}

func hasYearFiles(dir string, year int) bool {
	_, err := os.Stat(yearDatabase(dir, year))
	return err == nil
}

// csvBytes: with a byte order mark, without which Excel reads é as Ã©.
func (s yearSheet) csvBytes() ([]byte, error) {
	b := bytes.NewBufferString("\uFEFF")
	w := csv.NewWriter(b)
	w.UseCRLF = true
	head := make([]string, len(s.cols))
	for i, c := range s.cols {
		head[i] = c.name
	}
	w.Write(head)
	for _, r := range s.rows {
		line := make([]string, len(r))
		for i, v := range r {
			line[i] = cellText(v)
		}
		w.Write(line)
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// compareYear holds a year's records against its files: whether they're the
// same, and how many lines there were and are.
func compareYear(dir string, year int, sheets []yearSheet) (same bool, before, after int) {
	same = true
	for _, s := range sheets {
		after += len(s.rows)
		now, err := s.csvBytes()
		old, oldErr := os.ReadFile(filepath.Join(dir, strconv.Itoa(year), "CSV", yearFile(year, s.name, "csv")))
		if err != nil || oldErr != nil || !bytes.Equal(now, old) {
			same = false
		}
		if lines, err := csv.NewReader(bytes.NewReader(old)).ReadAll(); err == nil && len(lines) > 0 {
			before += len(lines) - 1
		}
	}
	return same, before, after
}

// writeYear makes a year's files in the work folder, then moves each into
// place: whoever opens the folder never finds half a file.
func writeYear(dir, work, snapshot string, year int, sheets []yearSheet) error {
	made, final := filepath.Join(work, strconv.Itoa(year)), filepath.Join(dir, strconv.Itoa(year))
	var files []string
	for _, sub := range []string{"Excel", "CSV"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(made, sub), 0o755), os.MkdirAll(filepath.Join(final, sub), 0o755)); err != nil {
			return err
		}
	}
	for _, s := range sheets {
		text, err := s.csvBytes()
		if err != nil {
			return err
		}
		var book bytes.Buffer
		if err := writeXLSX(&book, fmt.Sprintf("%s %d", s.name, year), s.cols, s.rows); err != nil {
			return err
		}
		for name, body := range map[string][]byte{
			filepath.Join("CSV", yearFile(year, s.name, "csv")):    text,
			filepath.Join("Excel", yearFile(year, s.name, "xlsx")): book.Bytes(),
		} {
			if err := os.WriteFile(filepath.Join(made, name), body, 0o644); err != nil {
				return err
			}
			files = append(files, name)
		}
	}
	database := yearFile(year, "Database", "sqlite")
	if err := copyFile(snapshot, filepath.Join(made, database)); err != nil {
		return err
	}
	for _, name := range append(files, database) {
		if err := os.Rename(filepath.Join(made, name), filepath.Join(final, name)); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// dayOf is a stored moment as the day it was entered as.
func dayOf(t time.Time) any {
	if t.Year() < 1900 { // no date
		return nil
	}
	return t.In(jakarta)
}

func dayOrNone(t *time.Time) any {
	if t == nil {
		return nil
	}
	return dayOf(*t)
}

func textOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func deref(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// yearOf is the year a record belongs to: its date's, or its number's
// ("012/KMA/26") for one without a date. 0: neither says.
func yearOf(day any, id string) int {
	if t, ok := day.(time.Time); ok {
		return t.Year()
	}
	if i := strings.LastIndex(id, "/"); i >= 0 {
		if yy, err := strconv.Atoi(id[i+1:]); err == nil && len(id)-i == 3 {
			return 2000 + yy
		}
	}
	return 0
}

// readYears reads every record out of a database file, by year and kind. Each
// year has every kind, in the same order, also those it has none of.
func readYears(path string) (map[int][]yearSheet, error) {
	db, err := gorm.Open(sqlite.Open("file:"+path+"?mode=ro"), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}

	var (
		orders     []dto.Orders
		items      []dto.Items
		invoices   []dto.Invoice
		deliveries []dto.Delivery
		boxes      []dto.DeliveryItem
		kasBons    []dto.FinanceHeader
		production []dto.ProductionItem
		operation  []dto.OperationItem
		suppliers  []dto.Supplier
		buktiKas   []dto.BuktiKasHeader
		cash       []dto.BuktiKasItem
		offers     []dto.Quotation
	)
	for _, list := range []any{&orders, &items, &invoices, &deliveries, &boxes, &kasBons, &production, &operation, &suppliers, &buktiKas, &cash} {
		if err := db.Order("id").Find(list).Error; err != nil {
			return nil, err
		}
	}
	if err := db.Preload("Items", func(tx *gorm.DB) *gorm.DB { return tx.Order("id") }).Order("id").Find(&offers).Error; err != nil {
		return nil, err
	}

	kinds := []yearSheet{
		{name: "Pesanan", cols: []sheetCol{{"No. Pesanan", false}, {"Tanggal", false}, {"Klien", false}, {"No. PO", false}, {"Tenggat Kirim", false}, {"Sampai", false}, {"Jumlah (pcs)", false}, {"Nilai (Rp)", false}, {"Dibatalkan", false}, {"Alasan Batal", false}}},
		{name: "Isi-Pesanan", cols: []sheetCol{{"No. Pesanan", false}, {"Tanggal", false}, {"Klien", false}, {"Barang", false}, {"Ukuran", false}, {"Jumlah", false}, {"Harga (Rp)", false}, {"Subtotal (Rp)", false}}},
		{name: "Invoice", cols: []sheetCol{{"No. Invoice", false}, {"Tanggal", false}, {"No. Pesanan", false}, {"Kepada", false}, {"Jenis", false}, {"Nilai Pesanan (Rp)", false}, {"Diskon (Rp)", false}, {"Ditagihkan (Rp)", true}, {"Jatuh Tempo", false}, {"Status", false}, {"Tanggal Bayar", false}}},
		{name: "Pengiriman", cols: []sheetCol{{"No. Pengiriman", false}, {"Jenis", false}, {"Tanggal", false}, {"No. Pesanan", false}, {"Penerima", false}, {"Alamat", false}, {"Kontak", false}, {"Telepon", false}, {"No. PO", false}, {"Barang", false}, {"Ukuran", false}, {"Jumlah", false}, {"Dus", false}}},
		{name: "Produksi", cols: []sheetCol{{"No. Kas Bon", false}, {"Tanggal", false}, {"Keterangan", false}, {"Bahan", false}, {"Pemasok", false}, {"Jumlah", false}, {"Satuan", false}, {"Harga (Rp)", false}, {"Total (Rp)", true}, {"No. Pesanan", false}}},
		{name: "Operasional", cols: []sheetCol{{"No. Kas Bon", false}, {"Tanggal", false}, {"Keterangan", false}, {"Kategori", false}, {"Uraian", false}, {"Total (Rp)", true}, {"No. Pesanan", false}}},
		{name: "Bukti-Kas", cols: []sheetCol{{"No. Bukti Kas", false}, {"Tanggal", false}, {"Keterangan", false}, {"Uraian", false}, {"Diterima (Rp)", true}, {"No. Pesanan", false}, {"No. Invoice", false}}},
		{name: "Penawaran", cols: []sheetCol{{"No. Penawaran", false}, {"Tanggal", false}, {"Klien", false}, {"U.P.", false}, {"Berlaku Sampai", false}, {"Hasil", false}, {"No. Pesanan", false}, {"Barang", false}, {"Ukuran", false}, {"Jumlah", false}, {"Harga (Rp)", false}, {"Subtotal (Rp)", false}}},
	}
	years := map[int][]yearSheet{}
	add := func(year int, kind string, row ...any) {
		if year == 0 {
			year = time.Now().In(jakarta).Year() // no year to go by: with the current one
		}
		if years[year] == nil {
			years[year] = append([]yearSheet(nil), kinds...)
		}
		for i := range years[year] {
			if s := &years[year][i]; s.name == kind {
				s.rows = append(s.rows, row)
			}
		}
	}

	type sum struct{ qty, value int64 }
	sums := map[string]sum{}
	for _, it := range items {
		s := sums[it.OrderId]
		sums[it.OrderId] = sum{s.qty + int64(it.Amount), s.value + it.SubTotal}
	}
	orderOf := map[string]dto.Orders{}
	for _, o := range orders {
		orderOf[o.Id] = o
		s := sums[o.Id]
		add(yearOf(dayOf(o.Date), o.Id), "Pesanan", o.Id, dayOf(o.Date), textOr(o.Company), textOr(o.PoNumber), dayOrNone(o.Deadline), dayOrNone(o.DeliveredAt), s.qty, s.value, dayOrNone(o.CancelledAt), textOr(o.CancelReason))
	}
	for _, it := range items {
		o := orderOf[it.OrderId]
		add(yearOf(dayOf(o.Date), it.OrderId), "Isi-Pesanan", it.OrderId, dayOf(o.Date), textOr(o.Company), it.ItemName, textOr(it.Size), int64(it.Amount), it.Price, it.SubTotal)
	}
	for _, inv := range invoices {
		kind, status, due := "Pelunasan", "Belum lunas", invoiceDue(inv)
		var paid any
		if inv.Type == "dp" {
			if kind = "DP"; deref(inv.DownPayment) == 0 {
				kind = "Penuh"
			}
		}
		switch inv.Status {
		case "paid":
			status, paid = "Lunas", dayOrNone(inv.PaidDate)
		case "cancelled": // nothing is asked for any more
			status, due = "Batal", 0
		}
		add(yearOf(dayOf(inv.Tanggal), inv.Id), "Invoice", inv.Id, dayOf(inv.Tanggal), inv.OrderId, inv.KepadaYth, kind, inv.Total, deref(inv.Discount), due, dayOrNone(inv.DueDate), status, paid)
	}
	inside := map[string][]dto.DeliveryItem{}
	for _, b := range boxes {
		inside[b.DeliveryId] = append(inside[b.DeliveryId], b)
	}
	for _, d := range deliveries {
		kind := "Delivery Order"
		if strings.EqualFold(d.Type, "SJ") {
			kind = "Surat Jalan"
		}
		head := []any{d.Id, kind, dayOf(d.Date), textOr(d.OrderId), textOr(d.Company), d.Address, textOr(d.ContactPerson), textOr(d.PhoneNumber), textOr(d.PoNumber)}
		year := yearOf(dayOf(d.Date), d.Id)
		if len(inside[d.Id]) == 0 {
			add(year, "Pengiriman", append(head[:len(head):len(head)], nil, nil, nil, nil)...)
		}
		for _, b := range inside[d.Id] {
			var box any
			if b.BoxNumber != nil {
				box = float64(*b.BoxNumber)
			}
			add(year, "Pengiriman", append(head[:len(head):len(head)], b.ItemName, textOr(b.Size), int64(b.Amount), box)...)
		}
	}
	supplierOf := map[int]string{}
	for _, s := range suppliers {
		supplierOf[int(s.Id)] = s.SupplierName
	}
	kasBonOf := map[string]dto.FinanceHeader{}
	for _, h := range kasBons {
		kasBonOf[h.Id] = h
	}
	for _, l := range production {
		h := kasBonOf[l.HeaderId]
		day := dayText(h.Date)
		add(yearOf(day, l.HeaderId), "Produksi", l.HeaderId, day, h.Description, l.MaterialName, supplierOf[l.SupplierId], l.Amount, l.SiUnit, l.Price, int64(math.Round(float64(l.Price)*l.Amount)), textOr(l.OrderId))
	}
	for _, l := range operation {
		h := kasBonOf[l.HeaderId]
		day := dayText(h.Date)
		add(yearOf(day, l.HeaderId), "Operasional", l.HeaderId, day, h.Description, l.Category, l.Description, l.Price, textOr(l.OrderId))
	}
	buktiKasOf := map[string]dto.BuktiKasHeader{}
	for _, h := range buktiKas {
		buktiKasOf[h.Id] = h
	}
	for _, l := range cash {
		h := buktiKasOf[l.HeaderId]
		day := dayText(h.Date)
		add(yearOf(day, l.HeaderId), "Bukti-Kas", l.HeaderId, day, h.Description, l.Description, l.Price, textOr(l.OrderId), textOr(l.InvoiceId))
	}
	for _, q := range offers {
		result := "Menunggu"
		if q.OrderId != nil {
			result = "Jadi pesanan"
		} else if q.DeclinedAt != nil {
			result = "Ditolak"
		}
		for _, l := range q.Items {
			add(yearOf(dayOf(q.Date), q.Id), "Penawaran", q.Id, dayOf(q.Date), q.Company, textOr(q.Attention), dayOrNone(q.ValidUntil), result, textOr(q.OrderId), l.ItemName, l.Size, int64(l.Amount), l.Price, int64(l.Amount)*l.Price)
		}
	}
	for _, sheets := range years {
		for _, s := range sheets {
			sortByDay(s)
		}
	}
	return years, nil
}

// dayText is dayOf for a Kas Bon's or Bukti Kas's date, which is stored as text.
func dayText(s string) any {
	if t, ok := buktiKasDate(s); ok {
		return dayOf(t)
	}
	return nil
}

// sortByDay puts a sheet in the order of its days, as the paper is kept. Lines
// of one day stay in the order of their number.
func sortByDay(s yearSheet) {
	at := 0
	for i, c := range s.cols {
		if c.name == "Tanggal" {
			at = i
		}
	}
	sort.SliceStable(s.rows, func(a, b int) bool {
		x, y := cellText(s.rows[a][at]), cellText(s.rows[b][at])
		if x != y {
			return x < y
		}
		return cellText(s.rows[a][0]) < cellText(s.rows[b][0])
	})
}
