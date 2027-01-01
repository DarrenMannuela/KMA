package handler

import (
	"archive/zip"
	"encoding/csv"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DarrenMannuela/KMA/dto"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "\uFEFF") {
		t.Errorf("%s has no byte order mark: Excel would misread its accents", path)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// sheetXML is a workbook's sheet, after checking every part of it is XML.
func sheetXML(t *testing.T, path string) string {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	sheet := ""
	for _, f := range z.File {
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		r.Close()
		for d := xml.NewDecoder(strings.NewReader(string(b))); ; {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s in %s: %v", f.Name, path, err)
			}
		}
		if strings.HasSuffix(f.Name, "sheet1.xml") {
			sheet = string(b)
		}
	}
	return sheet
}

func cell(rows [][]string, row int, head string) string {
	for i, h := range rows[0] {
		if h == head {
			return rows[row][i]
		}
	}
	return "no column " + head
}

// A finished year gets its folder; the one that's running doesn't. What
// belongs to which is decided by the day in Jakarta, where 1 January starts
// at 17:00 UTC on 31 December.
func TestYearFiles(t *testing.T) {
	db := Connect()
	lastDay := time.Date(2071, 12, 30, 17, 0, 0, 0, time.UTC)  // 31 December 2071
	firstDay := time.Date(2071, 12, 31, 17, 0, 0, 0, time.UTC) // 1 January 2072
	company, size := `PT "MAJU" & CO, CAFÉ`, "L"
	dp := int64(400_000)
	seed(t, &dto.Orders{Id: "901/KMA/71", Date: lastDay, Company: &company}, &dto.Orders{Id: "901/KMA/72", Date: firstDay, Company: &company})
	seed(t, &dto.Items{OrderId: "901/KMA/71", ItemName: "KAOS", Size: &size, Amount: 20, Price: 50_000, SubTotal: 1_000_000},
		&dto.Items{OrderId: "901/KMA/72", ItemName: "TOPI", Size: &size, Amount: 5, Price: 30_000, SubTotal: 150_000})
	seed(t, &dto.Invoice{Id: "901/INV/71", OrderId: "901/KMA/71", Type: "dp", Total: 1_000_000, DownPayment: &dp, Status: "paid", Tanggal: lastDay},
		&dto.Invoice{Id: "902/INV/71", OrderId: "901/KMA/71", Type: "pelunasan", Total: 1_000_000, ArReceivable: 600_000, Status: "cancelled", Tanggal: lastDay},
		&dto.Invoice{Id: "901/INV/72", OrderId: "901/KMA/71", Type: "pelunasan", Total: 1_000_000, ArReceivable: 600_000, Status: "unpaid", Tanggal: firstDay})
	supplier := dto.Supplier{SupplierName: "TOKO KAIN", SupplierCategory: "fabric"}
	seed(t, &supplier)
	seed(t, &dto.FinanceHeader{Id: "91/KB/71", Date: "2071-12-30T17:00:00.000Z", Description: "KAIN"}, &dto.FinanceHeader{Id: "91/KB/72", Date: "2072-01-01", Description: "BARU"})
	seed(t, &dto.ProductionItem{HeaderId: "91/KB/71", MaterialName: "COMBED", Price: 30_001, Amount: 2.5, SiUnit: "kg", SupplierId: int(supplier.Id)},
		&dto.OperationItem{HeaderId: "91/KB/71", Category: "GAJI", Description: "GAJI", Price: 2_000_000},
		&dto.OperationItem{HeaderId: "91/KB/72", Category: "SEWA", Description: "SEWA", Price: 9_000_000})

	dir := t.TempDir()
	file := func(parts ...string) string { return filepath.Join(append([]string{dir, "2071"}, parts...)...) }

	// The last minute of the year: it isn't over yet.
	if err := MakeYearFiles(dir, time.Date(2071, 12, 31, 16, 59, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if hasYearFiles(dir, 2071) {
		t.Fatal("2071 was written before it was over")
	}
	// Midnight in Jakarta.
	newYear := time.Date(2071, 12, 31, 17, 0, 0, 0, time.UTC)
	if err := MakeYearFiles(dir, newYear); err != nil {
		t.Fatal(err)
	}
	if hasYearFiles(dir, 2072) {
		t.Error("2072 has a folder though it only just began")
	}
	for _, kind := range []string{"Pesanan", "Isi-Pesanan", "Invoice", "Pengiriman", "Produksi", "Operasional", "Bukti-Kas", "Penawaran"} {
		readCSV(t, file("CSV", "KMA-2071-"+kind+".csv"))
		sheetXML(t, file("Excel", "KMA-2071-"+kind+".xlsx"))
	}
	if left, _ := os.ReadDir(dir); len(left) > 0 && strings.HasPrefix(left[0].Name(), ".") {
		t.Errorf("the work folder was left behind: %s", left[0].Name())
	}

	orders := readCSV(t, file("CSV", "KMA-2071-Pesanan.csv"))
	if len(orders) != 2 || cell(orders, 1, "No. Pesanan") != "901/KMA/71" || cell(orders, 1, "Tanggal") != "2071-12-31" || cell(orders, 1, "Klien") != company || cell(orders, 1, "Nilai (Rp)") != "1000000" {
		t.Errorf("orders: %q", orders)
	}
	invoices := readCSV(t, file("CSV", "KMA-2071-Invoice.csv"))
	if len(invoices) != 3 || cell(invoices, 1, "Ditagihkan (Rp)") != "400000" || cell(invoices, 1, "Status") != "Lunas" || cell(invoices, 2, "Ditagihkan (Rp)") != "0" || cell(invoices, 2, "Status") != "Batal" {
		t.Errorf("invoices: %q", invoices)
	}
	made := readCSV(t, file("CSV", "KMA-2071-Produksi.csv"))
	if len(made) != 2 || cell(made, 1, "Pemasok") != "TOKO KAIN" || cell(made, 1, "Jumlah") != "2.5" || cell(made, 1, "Total (Rp)") != "75003" {
		t.Errorf("production: %q", made)
	}
	costs := readCSV(t, file("CSV", "KMA-2071-Operasional.csv"))
	if len(costs) != 2 || cell(costs, 1, "Total (Rp)") != "2000000" {
		t.Errorf("operations: %q", costs)
	}
	// In Excel: a real date (31 December 2071 is day 62823), a real amount, a
	// total, and the name's quotes and & as they are.
	sheet := sheetXML(t, file("Excel", "KMA-2071-Operasional.xlsx"))
	for _, want := range []string{`<v>62823</v>`, `<v>2000000</v>`, `<f>SUM(F2:F2)</f><v>2000000</v>`} {
		if !strings.Contains(sheet, want) {
			t.Errorf("no %s in %s", want, sheet)
		}
	}
	if s := sheetXML(t, file("Excel", "KMA-2071-Pesanan.xlsx")); !strings.Contains(s, `PT &#34;MAJU&#34; &amp; CO, CAFÉ`) {
		t.Errorf("the client's name isn't whole in %s", s)
	}
	// The database copy opens by itself and holds everything.
	old, err := gorm.Open(sqlite.Open("file:"+file("KMA-2071-Database.sqlite")+"?mode=ro&immutable=1"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var check, mode string
	var n int64
	old.Raw("PRAGMA integrity_check").Scan(&check)
	old.Raw("PRAGMA journal_mode").Scan(&mode)
	old.Model(&dto.Orders{}).Where("id LIKE '901/KMA/7%'").Count(&n)
	if conn, err := old.DB(); err == nil {
		conn.Close()
	}
	if check != "ok" || n != 2 || mode == "wal" {
		t.Errorf("database copy: %s, %d orders, journal %s", check, n, mode)
	}

	// December's rent entered on 5 January still goes into 2071's files…
	seed(t, &dto.OperationItem{HeaderId: "91/KB/71", Category: "SEWA", Description: "SEWA DESEMBER", Price: 500_000})
	if err := MakeYearFiles(dir, newYear.AddDate(0, 0, 5)); err != nil {
		t.Fatal(err)
	}
	if costs = readCSV(t, file("CSV", "KMA-2071-Operasional.csv")); len(costs) != 3 {
		t.Errorf("after an entry in January: %q", costs)
	}
	if s := sheetXML(t, file("Excel", "KMA-2071-Operasional.xlsx")); !strings.Contains(s, `<f>SUM(F2:F3)</f><v>2500000</v>`) {
		t.Errorf("the Excel file wasn't brought up to date: %s", s)
	}
	// …and nothing is rewritten on a day nothing changed.
	before, _ := os.Stat(file("KMA-2071-Database.sqlite"))
	if err := MakeYearFiles(dir, newYear.AddDate(0, 0, 6)); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(file("KMA-2071-Database.sqlite")); !os.SameFile(before, after) {
		t.Error("rewritten though nothing changed")
	}
	// A database that has lost most of the year doesn't replace its files.
	db.Where("header_id = ?", "91/KB/71").Delete(&dto.OperationItem{})
	db.Where("header_id = ?", "91/KB/71").Delete(&dto.ProductionItem{})
	db.Where("order_id LIKE ?", "901/KMA/71").Delete(&dto.Invoice{})
	db.Where("order_id LIKE ?", "901/KMA/71").Delete(&dto.Items{})
	if err := MakeYearFiles(dir, newYear.AddDate(0, 0, 7)); err != nil {
		t.Fatal(err)
	}
	if costs = readCSV(t, file("CSV", "KMA-2071-Operasional.csv")); len(costs) != 3 {
		t.Errorf("replaced by a database that lost its records: %q", costs)
	}
	// From February a year is closed.
	seed(t, &dto.OperationItem{HeaderId: "91/KB/71", Category: "SEWA", Description: "A", Price: 1}, &dto.OperationItem{HeaderId: "91/KB/71", Category: "SEWA", Description: "B", Price: 1},
		&dto.OperationItem{HeaderId: "91/KB/71", Category: "SEWA", Description: "C", Price: 1}, &dto.OperationItem{HeaderId: "91/KB/71", Category: "SEWA", Description: "D", Price: 1})
	if err := MakeYearFiles(dir, newYear.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if costs = readCSV(t, file("CSV", "KMA-2071-Operasional.csv")); len(costs) != 3 {
		t.Errorf("changed after January: %q", costs)
	}
}

// An invoice from before ar_receivable was stored has 0 there; it still asks
// for what's left (six of 2026's did, Rp 23.617.500 missing from the total).
func TestInvoiceDueOfAnOldInvoice(t *testing.T) {
	dp, discount := int64(4_550_000), int64(50_000)
	for _, c := range []struct {
		inv  dto.Invoice
		want int64
	}{
		{dto.Invoice{Type: "pelunasan", Total: 9_100_000, DownPayment: &dp, Remaining: 4_550_000}, 4_550_000},
		{dto.Invoice{Type: "pelunasan", Total: 9_100_000, DownPayment: &dp, Remaining: 4_550_000, Discount: &discount}, 4_500_000},
		{dto.Invoice{Type: "pelunasan", Total: 9_100_000, DownPayment: &dp, Remaining: 50_000, Discount: &discount}, 0},
		{dto.Invoice{Type: "pelunasan", Remaining: 600_000, ArReceivable: 500_000, Discount: &discount}, 500_000},
		{dto.Invoice{Type: "dp", Total: 9_100_000, DownPayment: &dp, Remaining: 4_550_000}, 4_550_000},
	} {
		if got := invoiceDue(c.inv); got != c.want {
			t.Errorf("%+v asks for %d, want %d", c.inv, got, c.want)
		}
	}
}

func TestYearOf(t *testing.T) {
	for _, c := range []struct {
		day  any
		id   string
		want int
	}{
		{dayOf(time.Date(2026, 12, 31, 17, 0, 0, 0, time.UTC)), "001/KMA/26", 2027},
		{dayOf(time.Date(2026, 12, 31, 16, 59, 0, 0, time.UTC)), "001/KMA/27", 2026},
		{dayOf(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)), "", 2027},
		{dayText("2026-12-31"), "", 2026},
		{dayText("2026-12-31T17:00:00.000Z"), "", 2027},
		{nil, "012/KMA/26", 2026},
		{dayOf(time.Time{}), "01/BK/KMA/25", 2025},
		{nil, "LAMA", 0},
	} {
		if got := yearOf(c.day, c.id); got != c.want {
			t.Errorf("yearOf(%v, %q) = %d, want %d", c.day, c.id, got, c.want)
		}
	}
}
