package database

import (
	"github.com/DarrenMannuela/KMA/dto"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func AutoMigrate() error {
	// Open the database file
	// Note: GORM will create kma.sqlite automatically if it doesn't exist
	db, err := gorm.Open(sqlite.Open("./db_data/kma.sqlite?_foreign_keys=on"), &gorm.Config{})
	if err != nil {
		return err
	}
	// Close this migration-only connection when done: the server uses its
	// own shared one (handler.Connect), and SQLite only folds the WAL back
	// into the main file once the last connection to it has closed.
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}

	// This creates the 'suppliers' table based on your Struct in the dto package
	err = db.AutoMigrate(&dto.Supplier{})
	if err != nil {
		return err
	}
	// SupplierMaterial/SupplierMaterialColor FK supplier_id, so they must
	// migrate right after Supplier itself.
	err = db.AutoMigrate(&dto.SupplierMaterial{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.SupplierDesign{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.SupplierMaterialColor{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.SupplierDocument{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.FinanceHeader{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.OperationItem{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.ProductionItem{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.BuktiKasHeader{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.BuktiKasItem{})
	if err != nil {
		return err
	}
	// Client + ClientContact + ClientItem + ClientItemPrice must migrate
	// before Orders — Orders now carries optional client_id/
	// client_contact_id FKs (see Orders.go) that reference these tables.
	err = db.AutoMigrate(&dto.Client{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.ClientContact{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.ClientItem{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.ClientItemPrice{})
	if err != nil {
		return err
	}
	if err := addDeliveredAt(db); err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.Orders{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.Invoice{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.Items{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.Delivery{})
	if err != nil {
		return err
	}
	err = db.AutoMigrate(&dto.DeliveryItem{})
	if err != nil {
		return err
	}
	if err := db.AutoMigrate(&dto.DeliveryPhoto{}, &dto.Quotation{}, &dto.QuotationItem{}); err != nil {
		return err
	}
	if err := db.AutoMigrate(&dto.Budget{}, &dto.RecurringCost{}, &dto.DeletedRecord{}, &dto.PrintLayout{}, &dto.InvoiceSheet{}, &dto.ChangeLog{}); err != nil {
		return err
	}
	// After Orders, which a reminder can point at.
	if err := db.AutoMigrate(&dto.Reminder{}); err != nil {
		return err
	}
	// Formatting whose invoice is gone (deleted or renamed before sheets
	// followed their invoice) would never be read again.
	return db.Exec("DELETE FROM invoice_sheets WHERE invoice_id NOT IN (SELECT id FROM invoices)").Error
}

// addDeliveredAt adds orders.delivered_at to a database from before orders
// were marked delivered by hand. Until then an order counted as delivered
// once it had a DO, so the ones whose every piece is on a DO get the date of
// their last DO: finished orders stay finished, rather than all going back to
// "delivering" (and late) the day this is installed. The column and the dates
// go in together, so a start-up cut short can't leave one without the other,
// and once the column is there this never runs again.
func addDeliveredAt(db *gorm.DB) error {
	m := db.Migrator()
	if !m.HasTable(&dto.Orders{}) || m.HasColumn(&dto.Orders{}, "delivered_at") {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("ALTER TABLE orders ADD COLUMN delivered_at datetime").Error; err != nil {
			return err
		}
		if !m.HasTable(&dto.Items{}) || !m.HasTable(&dto.DeliveryItem{}) || !m.HasColumn(&dto.Delivery{}, "order_id") {
			return nil // too old to have deliveries that belong to an order
		}
		return tx.Exec(`
			UPDATE orders SET delivered_at = (SELECT MAX(d.date) FROM deliveries d WHERE d.order_id = orders.id AND d.type = 'DO')
			WHERE EXISTS (SELECT 1 FROM deliveries d WHERE d.order_id = orders.id AND d.type = 'DO')
			AND NOT EXISTS (SELECT 1 FROM deliveries d WHERE d.order_id = orders.id AND d.type = 'DO' AND julianday(d.date) > julianday('now'))
			AND EXISTS (SELECT 1 FROM items i WHERE i.order_id = orders.id)
			AND NOT EXISTS (
				SELECT 1 FROM items i WHERE i.order_id = orders.id
				GROUP BY i.item_name, COALESCE(i.size, '')
				HAVING SUM(i.amount) > COALESCE((
					SELECT SUM(di.amount) FROM delivery_items di JOIN deliveries d ON d.id = di.delivery_id
					WHERE d.order_id = orders.id AND di.item_name = i.item_name AND COALESCE(di.size, '') = COALESCE(i.size, '')), 0))`).Error
	})
}
