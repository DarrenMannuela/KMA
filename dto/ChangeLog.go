package dto

import "time"

// One change to an order, invoice or delivery: who made it, when, and what
// it changed. The order, invoice and delivery pages show these as their
// history ("Andi changed the quantity of Kaos L from 50 to 60, 14:32").
//
// Kind and RecordId are the record the change belongs to; OrderId is the
// order it falls under (an order's own id, or the order of an invoice or
// delivery), so an order's history takes in its invoices and deliveries
// too. Changes is a JSON list of {field, from, to}. Nothing here is
// removed when a record is deleted: Undo brings the record back with its
// history, and the history of a record gone for good says who deleted it.
type ChangeLog struct {
	Id       uint64    `gorm:"primaryKey" json:"id"`
	Kind     string    `gorm:"not null;index:idx_change_logs_record,priority:1" json:"kind"`
	RecordId string    `gorm:"not null;index:idx_change_logs_record,priority:2" json:"record_id"`
	OrderId  *string   `gorm:"index" json:"order_id"`
	Action   string    `gorm:"not null" json:"action"`
	Subject  string    `gorm:"not null;default:''" json:"subject"` // a line's name, when the change is to one of its lines
	Changes  string    `gorm:"not null;default:'[]'" json:"-"`
	UserId   uint      `json:"user_id"`
	UserName string    `gorm:"not null;default:''" json:"user_name"`
	At       time.Time `gorm:"not null" json:"at"`
}
