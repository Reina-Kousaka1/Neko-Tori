package catalog

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var nailDesignLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.'!?+-]{0,63}$`)

// Product is a validated, read-only view of one configured NekoDB item.
type Product struct {
	ID             string
	Name           string
	Price          int64
	StockLimit     int64
	RemainingStock int64
	CollectionID   string
	Category       string
	NailDesign     *NailDesign
	PreviewURL     string
}

// ValidPreviewURL accepts a bounded HTTPS link without credentials, query
// parameters, fragments, whitespace, or Discord mention syntax. It does not
// verify that the host is publicly reachable.
func (p Product) ValidPreviewURL() bool {
	value := p.PreviewURL
	if value == "" {
		return true
	}
	if len(value) > 512 || strings.ContainsAny(value, " \t\r\n<>\\@?#") {
		return false
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Opaque != "" || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawFragment != "" {
		return false
	}
	return parsed.Port() == "" || parsed.Port() == "443"
}

// NailDesign contains validated presentation metadata for one nail-studio item.
type NailDesign struct {
	Colors []string
	Shape  string
	Length string
	Design string
	Finish string
	Rarity string
	Season string
}

// ActiveCollection is the validated current calendar selection for one guild.
type ActiveCollection struct {
	GuildID      string
	CollectionID string
	Name         string
	TimeZone     string
	LocalDate    string
	Season       string
	Segment      string
	EventID      string
	EvaluatedAt  time.Time
}

// ValidNailMetadata accepts only the versioned nail category and bounded enums.
func (p Product) ValidNailMetadata() bool {
	if p.Category == "" {
		return p.NailDesign == nil
	}
	d := p.NailDesign
	if p.Category != "nails" || d == nil || len(d.Colors) == 0 || len(d.Colors) > 4 ||
		!in(d.Shape, "almond", "coffin", "oval", "square", "stiletto") ||
		!in(d.Length, "short", "medium", "long") || !nailDesignLabel.MatchString(d.Design) ||
		!in(d.Finish, "glossy", "matte", "chrome", "pearl", "cat-eye", "french") ||
		!in(d.Rarity, "common", "uncommon", "rare", "epic", "legendary") ||
		(d.Season != "" && !in(d.Season, "spring", "summer", "autumn", "winter")) {
		return false
	}
	for _, color := range d.Colors {
		if len(color) != 7 || color[0] != '#' {
			return false
		}
		if _, err := strconv.ParseUint(color[1:], 16, 24); err != nil {
			return false
		}
	}
	return true
}

func in(value string, choices ...string) bool {
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}

// WardrobeItem is one cosmetic item currently equipped in a guild slot.
type WardrobeItem struct {
	Slot       string
	ItemID     string
	Name       string
	EquippedAt time.Time
}

// WardrobePreset is one named outfit saved by a guild member.
type WardrobePreset struct {
	Name    string
	Items   []WardrobeItem
	SavedAt time.Time
}

// Transformation is the caller's guild-scoped cosmetic Neko look.
type Transformation struct {
	GuildID   string
	UserID    string
	Variant   string
	Ears      string
	Tail      string
	Outfit    string
	StartedAt time.Time
	ExpiresAt time.Time
}

// EconomyLedgerEntry is one validated wallet transaction from NekoDB.
type EconomyLedgerEntry struct {
	Sequence       uint64
	ID             string
	GuildID        string
	UserID         string
	Kind           string
	WalletDelta    int64
	BankDelta      int64
	WalletBalance  int64
	BankBalance    int64
	CounterpartyID string
	Reference      string
	OccurredAt     time.Time
}

// EconomyHistoryPage is a bounded newest-first page for one wallet.
type EconomyHistoryPage struct {
	Entries    []EconomyLedgerEntry
	NextCursor string
	More       bool
}
