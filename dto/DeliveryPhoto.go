package dto

import "time"

// A photo kept with a delivery: the DO or Surat Jalan the client signed, or
// the goods as they were handed over. A delivery can have several (a DO of
// four boxes is two sheets). UploadedBy is a name rather than an account's
// number, as in the history, so it still reads right once that account is gone.
type DeliveryPhoto struct {
	Id         uint64    `json:"id" gorm:"primaryKey;autoIncrement"` // autoIncrement: a deleted photo's number is never used again, so Undo can't collide
	DeliveryId string    `json:"delivery_id" gorm:"index;not null"`
	PhotoPath  string    `json:"photo_path" gorm:"not null"`
	UploadedBy string    `json:"uploaded_by" gorm:"not null;default:''"`
	UploadedAt time.Time `json:"uploaded_at" gorm:"not null"`
	Delivery   Delivery  `json:"-" gorm:"foreignKey:DeliveryId;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
}
