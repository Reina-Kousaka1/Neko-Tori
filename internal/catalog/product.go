package catalog

// Product is a validated, read-only view of one configured NekoDB item.
type Product struct {
	ID             string
	Name           string
	Price          int64
	StockLimit     int64
	RemainingStock int64
}
