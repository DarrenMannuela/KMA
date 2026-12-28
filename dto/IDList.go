package dto

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
)

// IDList is a short list of row ids kept in one column as JSON ("[3,7]").
// nil is NULL, which is not the same as an empty list: see
// Orders.WorkDesigns.
type IDList []uint64

func (IDList) GormDataType() string { return "text" }

func (l IDList) Value() (driver.Value, error) {
	if l == nil {
		return nil, nil
	}
	b, err := json.Marshal([]uint64(l))
	return string(b), err
}

func (l *IDList) Scan(src any) error {
	var b []byte
	switch v := src.(type) {
	case nil:
		*l = nil
		return nil
	case string:
		b = []byte(v)
	case []byte:
		b = v
	default:
		return fmt.Errorf("can't read a list of ids from %T", src)
	}
	return json.Unmarshal(b, (*[]uint64)(l))
}
