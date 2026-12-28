package dto

import "time"

// A price offer (Surat Penawaran Harga) sent to a client before there's an
// order. Where it stands isn't stored but read from it: OrderId set = it
// became that order; DeclinedAt set = the client said no; otherwise it's
// waiting, until ValidUntil passes. Deleting the order clears OrderId, so
// the offer is simply waiting again.
type Quotation struct {
	Id       string  `json:"id" gorm:"primaryKey"`
	ClientId *uint64 `json:"client_id" gorm:"index"`
	Company  string  `json:"company" gorm:"not null;default:''"`
	// Who it's addressed to at the client (U.P.).
	Attention  *string    `json:"attention"`
	Date       time.Time  `json:"date"`
	ValidUntil *time.Time `json:"valid_until"`
	// The terms printed under the prices.
	Notes      *string         `json:"notes"`
	DeclinedAt *time.Time      `json:"declined_at"`
	OrderId    *string         `json:"order_id" gorm:"index"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Items      []QuotationItem `json:"items" gorm:"foreignKey:QuotationId;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
	Client     *Client         `json:"-" gorm:"foreignKey:ClientId;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;"`
	Order      *Orders         `json:"-" gorm:"foreignKey:OrderId;constraint:OnUpdate:CASCADE,OnDelete:SET NULL;"`
}

// One offered line. They're saved as a whole with their quotation, in the
// order they were typed (their ids).
type QuotationItem struct {
	Id          uint64 `json:"id" gorm:"primaryKey"`
	QuotationId string `json:"-" gorm:"index;not null"`
	ItemName    string `json:"item_name" gorm:"not null"`
	Size        string `json:"size" gorm:"not null;default:''"`
	Amount      int    `json:"amount"`
	Price       int64  `json:"price"`
}
