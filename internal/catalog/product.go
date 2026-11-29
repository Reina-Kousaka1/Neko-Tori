package catalog

import "time"

// Product is a validated, read-only view of one configured NekoDB item.
type Product struct {
	ID             string
	Name           string
	Price          int64
	StockLimit     int64
	RemainingStock int64
}

// WardrobeItem is one cosmetic item currently equipped in a guild slot.
type WardrobeItem struct {
	Slot       string
	ItemID     string
	Name       string
	EquippedAt time.Time
}
