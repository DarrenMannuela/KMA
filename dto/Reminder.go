package dto

import "time"

// Something to follow up, written down by hand on the dashboard ("call the
// hotel about the DP") and shared by everyone: what to do, by when, and for
// which order, if it's about one. Ticking it off sets DoneAt and DoneBy.
type Reminder struct {
	Id   uint64 `json:"id" gorm:"primaryKey"`
	Text string `json:"text" gorm:"not null"`
	// A plain day ("2026-12-31"), or null for no day in particular.
	Due *string `json:"due"`
	// Cleared when the order is deleted (its Undo links it back).
	OrderId   *string    `json:"order_id" gorm:"index"`
	CreatedAt time.Time  `json:"created_at"`
	CreatedBy string     `json:"created_by" gorm:"not null;default:''"`
	DoneAt    *time.Time `json:"done_at" gorm:"index"`
	DoneBy    string     `json:"done_by" gorm:"not null;default:''"`
	Order     *Orders    `json:"-" gorm:"foreignKey:OrderId;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;"`
}
