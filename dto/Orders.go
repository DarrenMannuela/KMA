package dto

import "time"

type Orders struct {
	Id       string    `json:"id" gorm:"primaryKey;default:01/KB/26"`
	Company  *string   `json:"company" default:"zenbu"`
	PoNumber *string   `json:"po_number" default:""`
	Date     time.Time `json:"date" default:""`
	// The day the client needs it delivered by, if one was agreed (nil = none).
	Deadline *time.Time `json:"deadline"`
	// The day it was delivered, set by hand once the goods have arrived (nil =
	// not yet). Making a DO or Surat Jalan doesn't set it: a DO is written
	// before anything leaves, and a Surat Jalan can carry only documents.
	DeliveredAt *time.Time `json:"delivered_at"`
	// For the workshop's sheet (the SPK): what to watch out for, and which
	// bordir/sablon designs go on it. No list (NULL) means nobody chose, and
	// the sheet shows the designs named on the order's Kas Bon lines; an empty
	// one means none on purpose.
	WorkNotes       *string `json:"work_notes"`
	WorkDesigns     IDList  `json:"work_designs"`
	ClientId        *uint64 `json:"client_id" gorm:"index"`
	ClientContactId *uint64 `json:"client_contact_id" gorm:"index"`
	// Set while the order is cancelled (nil = active), with the reason given,
	// if any. Cancelling also marks its unpaid invoices "cancelled", so they
	// stop counting as money owed; reactivating puts them back to "unpaid".
	CancelledAt   *time.Time     `json:"cancelled_at"`
	CancelReason  *string        `json:"cancel_reason"`
	Client        *Client        `json:"-" gorm:"foreignKey:ClientId;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;"`
	ClientContact *ClientContact `json:"-" gorm:"foreignKey:ClientContactId;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;"`
}
