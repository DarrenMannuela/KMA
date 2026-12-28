package database

import (
	"os"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// A database made before quantities took decimals (amount was an integer
// column) migrates with its rows and constraints intact, and then keeps 2.5.
func TestOldProductionItemsMigrate(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(dir)
	os.MkdirAll("db_data", 0o755)

	old, err := gorm.Open(sqlite.Open("./db_data/kma.sqlite?_foreign_keys=on"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE `suppliers` (`id` integer PRIMARY KEY AUTOINCREMENT,`supplier_name` text,`supplier_category` text)",
		"CREATE TABLE `finance_headers` (`id` text,`date` text,`description` text,PRIMARY KEY (`id`))",
		"CREATE TABLE `production_items` (`id` integer PRIMARY KEY AUTOINCREMENT,`header_id` text,`material_name` text,`price` integer,`si_unit` text,`amount` integer,`supplier_id` integer,CONSTRAINT `fk_production_items_header` FOREIGN KEY (`header_id`) REFERENCES `finance_headers`(`id`) ON DELETE CASCADE ON UPDATE CASCADE,CONSTRAINT `fk_production_items_supplier` FOREIGN KEY (`supplier_id`) REFERENCES `suppliers`(`id`))",
		"INSERT INTO suppliers (supplier_name, supplier_category) VALUES ('SAI', 'sablon')",
		"INSERT INTO finance_headers VALUES ('01/KB/26', '2026-01-02', 'BAHAN')",
		"INSERT INTO production_items (header_id, material_name, price, si_unit, amount, supplier_id) VALUES ('01/KB/26', 'DRILL', 30000, 'meter', 3, 1)",
	} {
		if err := old.Exec(q).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if db, err := old.DB(); err == nil {
		db.Close()
	}

	if err := AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	db, _ := gorm.Open(sqlite.Open("./db_data/kma.sqlite?_foreign_keys=on"), &gorm.Config{})
	defer func() {
		if s, err := db.DB(); err == nil {
			s.Close()
		}
	}()
	var row struct {
		MaterialName string
		Amount       float64
		OrderId      *string
	}
	if err := db.Raw("SELECT material_name, amount, order_id FROM production_items WHERE id = 1").Scan(&row).Error; err != nil || row.MaterialName != "DRILL" || row.Amount != 3 {
		t.Fatalf("old row after migrating: %+v, %v", row, err)
	}
	if err := db.Exec("INSERT INTO production_items (header_id, material_name, price, si_unit, amount, supplier_id) VALUES ('01/KB/26', 'KAIN', 1, 'meter', 2.5, 1)").Error; err != nil {
		t.Fatal(err)
	}
	db.Raw("SELECT material_name, amount FROM production_items WHERE material_name = 'KAIN'").Scan(&row)
	if row.Amount != 2.5 {
		t.Errorf("2.5 meters came back as %v", row.Amount)
	}
	if err := db.Exec("INSERT INTO production_items (header_id, material_name, price, amount, supplier_id) VALUES ('NOPE', 'X', 1, 1, 1)").Error; err == nil {
		t.Error("the Kas Bon foreign key was lost in the migration")
	}
}

// Orders from before they were marked delivered by hand: one whose every
// piece is on a DO keeps counting as delivered, from its last DO. One partly
// on a DO, with an empty DO, with only a Surat Jalan, with a DO dated ahead or
// with none isn't marked. It happens once: a mark taken off later stays off.
func TestOldOrdersKeepDelivered(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(dir)
	os.MkdirAll("db_data", 0o755)
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open("./db_data/kma.sqlite?_foreign_keys=on"), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	shut := func(db *gorm.DB) {
		if s, err := db.DB(); err == nil {
			s.Close()
		}
	}

	if err := AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	old := open()
	for _, q := range []string{
		"ALTER TABLE orders DROP COLUMN delivered_at",
		"INSERT INTO orders (id, date) VALUES ('ALL','2026-01-01'),('TWO','2026-01-01'),('PART','2026-01-01'),('EMPTY','2026-01-01'),('SJ','2026-01-01'),('AHEAD','2026-01-01'),('NONE','2026-01-01')",
		`INSERT INTO items (order_id, item_name, size, amount, price, sub_total) VALUES
			('ALL','POLO','M',10,1,10),('ALL','TOPI',NULL,5,1,5),('TWO','POLO','M',10,1,10),('PART','POLO','M',10,1,10),('PART','TOPI','',5,1,5),
			('EMPTY','POLO','M',10,1,10),('SJ','POLO','M',10,1,10),('AHEAD','POLO','M',10,1,10),('NONE','POLO','M',10,1,10)`,
		`INSERT INTO deliveries (id, type, date, order_id) VALUES
			('A1','DO','2026-02-01 17:00:00+00:00','ALL'),('A2','SJ','2026-02-09 17:00:00+00:00','ALL'),
			('T1','DO','2026-02-01 17:00:00+00:00','TWO'),('T2','DO','2026-02-05 17:00:00+00:00','TWO'),
			('P1','DO','2026-02-01 17:00:00+00:00','PART'),('E1','DO','2026-02-01 17:00:00+00:00','EMPTY'),
			('S1','SJ','2026-02-01 17:00:00+00:00','SJ'),('H1','DO','2999-02-01 17:00:00+00:00','AHEAD')`,
		`INSERT INTO delivery_items (delivery_id, item_name, size, amount) VALUES
			('A1','POLO','M',10),('A1','TOPI','',5),('T1','POLO','M',4),('T2','POLO','M',6),('P1','POLO','M',10),('P1','TOPI','',4),
			('S1','INVOICE',NULL,1),('H1','POLO','M',10)`,
	} {
		if err := old.Exec(q).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	shut(old)

	marked := func() map[string]string {
		db := open()
		defer shut(db)
		var rows []struct{ Id, Day string }
		if err := db.Raw("SELECT id, substr(delivered_at, 1, 10) AS day FROM orders WHERE delivered_at IS NOT NULL").Scan(&rows).Error; err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			out[r.Id] = r.Day
		}
		return out
	}
	if err := AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	if got := marked(); len(got) != 2 || got["ALL"] != "2026-02-01" || got["TWO"] != "2026-02-05" {
		t.Fatalf("marked after the upgrade: %v", got)
	}
	db := open()
	if err := db.Exec("UPDATE orders SET delivered_at = NULL WHERE id = 'ALL'").Error; err != nil {
		t.Fatal(err)
	}
	shut(db)
	if err := AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	if got := marked(); len(got) != 1 || got["TWO"] == "" {
		t.Fatalf("a second start-up marked orders again: %v", got)
	}
}
