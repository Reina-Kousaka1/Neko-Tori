// Package presence implements the deterministic, local half of the sister-bot
// presence protocol. It has no network or database dependency.
package presence

import (
	_ "embed"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"
)

const (
	Version                      = "sister-presence-v1"
	RotationInterval             = 120 * time.Second
	DefaultClockSettle           = 5 * time.Second
	MaxActivityCodePoints        = 128
	MinimumGatewayUpdateGap      = 20 * time.Second
	RoleNekoTori            Role = "neko-tori"
	RoleMidnightNeko        Role = "midnight-neko"
)

var ErrInvalidSchedule = errors.New("invalid sister presence schedule")

// Activity is the activity type plus text to display. New catalog entries use
// "custom" so Discord displays the exact status without a "Playing" prefix.
type Activity struct {
	Type string
	Text string
}

type Role string

type DateRange struct {
	Start string // MM-DD, inclusive
	End   string // MM-DD, exclusive
}

// Schedule's zero value is not valid. LoadSchedule supplies validated defaults.
type Schedule struct {
	TimeZone    string
	Rotation    time.Duration
	ClockSettle time.Duration
	Ranges      map[string]DateRange
	location    *time.Location
}

type Message struct {
	ID       string
	Type     string
	Text     string
	Category string
}

type Pair struct {
	ID       string
	Category string
	Type     string
	Weight   uint32
	Tori     string
	Midnight string
}

type MusicTrack struct {
	GuildID string
	Title   string
	Artist  string
}

type Selection struct {
	Version      string
	Digest       uint64
	WindowID     int64
	PairID       string
	Category     string
	Matching     bool
	Activity     Activity
	MusicGuildID string
}

type Catalog struct {
	version string
	digest  uint64
	solos   map[string]map[Role][]Message
	pairs   map[string][]Pair
}

//go:embed catalog.tsv
var embeddedCatalog string

const (
	// Update only together with the byte-identical catalog in both repositories.
	expectedCatalogDigest uint64 = 0x9AD0BA47EE6FA4BD
)

// LoadCatalog parses the embedded catalog and refuses an unexpected digest.
func LoadCatalog() (*Catalog, error) {
	return ParsePinnedCatalog(embeddedCatalog, expectedCatalogDigest)
}

// ParsePinnedCatalog validates the common data format and the exact digest a
// build was pinned to. A mismatch disables synchronized presence safely.
func ParsePinnedCatalog(source string, expected uint64) (*Catalog, error) {
	catalog, err := ParseCatalog(source)
	if err != nil {
		return nil, err
	}
	if catalog.digest != expected {
		return nil, fmt.Errorf("presence catalog digest mismatch: got %016x want %016x", catalog.digest, expected)
	}
	return catalog, nil
}

// ParseCatalog validates the versioned TSV catalog and computes its stable
// FNV-1a digest over parsed UTF-8 fields separated by NUL bytes.
func ParseCatalog(source string) (*Catalog, error) {
	catalog := &Catalog{solos: make(map[string]map[Role][]Message), pairs: make(map[string][]Pair)}
	seen := make(map[string]struct{})
	digest := fnv.New64a()
	versionSeen := false
	for lineNo, line := range strings.Split(source, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		for _, field := range fields {
			_, _ = digest.Write([]byte(field))
			_, _ = digest.Write([]byte{0})
		}
		switch fields[0] {
		case "VERSION":
			if len(fields) != 2 || versionSeen || fields[1] != Version {
				return nil, fmt.Errorf("invalid presence catalog version at line %d", lineNo+1)
			}
			catalog.version, versionSeen = fields[1], true
		case "SOLO":
			if len(fields) != 6 || !validCategory(fields[1]) || !validRole(Role(fields[3])) ||
				!validActivityType(fields[4]) || !validID(fields[2]) || strings.TrimSpace(fields[5]) == "" ||
				utf8.RuneCountInString(fields[5]) > MaxActivityCodePoints {
				return nil, fmt.Errorf("invalid solo presence entry at line %d", lineNo+1)
			}
			if _, ok := seen[fields[2]]; ok {
				return nil, fmt.Errorf("duplicate presence catalog ID at line %d", lineNo+1)
			}
			seen[fields[2]] = struct{}{}
			if catalog.solos[fields[1]] == nil {
				catalog.solos[fields[1]] = make(map[Role][]Message)
			}
			role := Role(fields[3])
			catalog.solos[fields[1]][role] = append(catalog.solos[fields[1]][role],
				Message{ID: fields[2], Type: fields[4], Text: fields[5], Category: fields[1]})
		case "PAIR":
			if len(fields) != 7 || !validCategory(fields[1]) || !validID(fields[2]) ||
				!validActivityType(fields[3]) || strings.TrimSpace(fields[5]) == "" ||
				strings.TrimSpace(fields[6]) == "" ||
				utf8.RuneCountInString(fields[5]) > MaxActivityCodePoints ||
				utf8.RuneCountInString(fields[6]) > MaxActivityCodePoints {
				return nil, fmt.Errorf("invalid matching presence entry at line %d", lineNo+1)
			}
			weight, err := strconv.ParseUint(fields[4], 10, 32)
			if err != nil || weight == 0 || weight > 100 {
				return nil, fmt.Errorf("invalid presence pair weight at line %d", lineNo+1)
			}
			if _, ok := seen[fields[2]]; ok {
				return nil, fmt.Errorf("duplicate presence catalog ID at line %d", lineNo+1)
			}
			seen[fields[2]] = struct{}{}
			catalog.pairs[fields[1]] = append(catalog.pairs[fields[1]], Pair{
				ID: fields[2], Category: fields[1], Type: fields[3], Weight: uint32(weight),
				Tori: fields[5], Midnight: fields[6],
			})
		default:
			return nil, fmt.Errorf("unknown presence catalog row at line %d", lineNo+1)
		}
	}
	if !versionSeen {
		return nil, errors.New("presence catalog has no version")
	}
	catalog.digest = digest.Sum64()
	if err := catalog.validateCounts(); err != nil {
		return nil, err
	}
	return catalog, nil
}

func (c *Catalog) validateCounts() error {
	if c == nil || c.version != Version {
		return errors.New("presence catalog version is invalid")
	}
	for _, category := range categories {
		required := 10
		if category == "standard" {
			required = 20
		}
		for _, role := range []Role{RoleNekoTori, RoleMidnightNeko} {
			if len(c.solos[category][role]) != required {
				return fmt.Errorf("presence catalog %s/%s count is %d, want %d",
					category, role, len(c.solos[category][role]), required)
			}
		}
		pairCount := 5
		if category == "standard" {
			pairCount = 10
		}
		if len(c.pairs[category]) != pairCount {
			return fmt.Errorf("presence catalog %s pair count is %d, want %d",
				category, len(c.pairs[category]), pairCount)
		}
	}
	return nil
}

var categories = []string{"standard", "spring", "summer", "autumn", "winter", "christmas", "new-year"}

func validCategory(value string) bool {
	for _, category := range categories {
		if value == category {
			return true
		}
	}
	return false
}

func validRole(role Role) bool { return role == RoleNekoTori || role == RoleMidnightNeko }

func validActivityType(value string) bool {
	switch value {
	case "custom", "playing", "listening", "watching", "competing":
		return true
	default:
		return false
	}
}

func validID(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' && r != '.' {
			return false
		}
	}
	return true
}

// LoadSchedule reads the same SISTER_PRESENCE_* calendar variables in both
// bots. The rotation cadence is intentionally fixed at 120 seconds.
func LoadSchedule(lookup func(string) (string, bool)) (Schedule, error) {
	if lookup == nil {
		return Schedule{}, ErrInvalidSchedule
	}
	value := func(key, fallback string) string {
		if raw, ok := lookup(key); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw)
		}
		return fallback
	}
	zone := value("SISTER_PRESENCE_TIME_ZONE", "Europe/Berlin")
	location, err := time.LoadLocation(zone)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: time zone", ErrInvalidSchedule)
	}
	if raw, ok := lookup("SISTER_PRESENCE_ROTATION_SECONDS"); ok && strings.TrimSpace(raw) != "" {
		seconds, parseErr := strconv.Atoi(strings.TrimSpace(raw))
		if parseErr != nil || time.Duration(seconds)*time.Second != RotationInterval {
			return Schedule{}, fmt.Errorf("%w: rotation must be 120 seconds", ErrInvalidSchedule)
		}
	}
	settle := DefaultClockSettle
	if raw, ok := lookup("SISTER_PRESENCE_CLOCK_TOLERANCE_SECONDS"); ok && strings.TrimSpace(raw) != "" {
		seconds, parseErr := strconv.Atoi(strings.TrimSpace(raw))
		if parseErr != nil || seconds < 0 || seconds > 30 {
			return Schedule{}, fmt.Errorf("%w: clock tolerance must be 0 through 30 seconds", ErrInvalidSchedule)
		}
		settle = time.Duration(seconds) * time.Second
	}
	defaults := map[string]string{
		"spring": "03-01/06-01", "summer": "06-01/09-01",
		"autumn": "09-01/12-01", "winter": "12-01/03-01",
		"christmas": "12-24/12-27", "new-year": "12-30/01-02",
	}
	ranges := make(map[string]DateRange, len(defaults))
	for category, fallback := range defaults {
		raw := value("SISTER_PRESENCE_"+strings.ToUpper(strings.ReplaceAll(category, "-", "_")), fallback)
		pieces := strings.Split(raw, "/")
		if len(pieces) != 2 || !validMonthDay(pieces[0]) || !validMonthDay(pieces[1]) || pieces[0] == pieces[1] {
			return Schedule{}, fmt.Errorf("%w: invalid %s range", ErrInvalidSchedule, category)
		}
		ranges[category] = DateRange{Start: pieces[0], End: pieces[1]}
	}
	return Schedule{TimeZone: zone, Rotation: RotationInterval, ClockSettle: settle, Ranges: ranges, location: location}, nil
}

func validMonthDay(value string) bool {
	parsed, err := time.ParseInLocation("01-02", value, time.UTC)
	return err == nil && parsed.Format("01-02") == value
}

// ActiveCategories returns standard plus the current season and any active
// special event. Special events never replace the seasonal pool.
func (s Schedule) ActiveCategories(now time.Time) []string {
	location := s.location
	if location == nil {
		location, _ = time.LoadLocation("Europe/Berlin")
	}
	local := now.Add(-s.ClockSettle).In(location)
	date := local.Format("01-02")
	active := []string{"standard"}
	for _, category := range []string{"spring", "summer", "autumn", "winter", "christmas", "new-year"} {
		if dateInRange(date, s.Ranges[category]) {
			active = append(active, category)
		}
	}
	return active
}

func dateInRange(date string, dateRange DateRange) bool {
	if dateRange.Start == "" || dateRange.End == "" {
		return false
	}
	if dateRange.Start < dateRange.End {
		return date >= dateRange.Start && date < dateRange.End
	}
	return date >= dateRange.Start || date < dateRange.End
}

// WindowID is anchored at the Unix epoch; the settle delay bounds transient
// disagreement around boundaries but cannot compensate for arbitrary clock skew.
func (s Schedule) WindowID(now time.Time) int64 {
	rotation := int64(RotationInterval / time.Second)
	if s.Rotation > 0 {
		rotation = int64(s.Rotation / time.Second)
	}
	seconds := now.Add(-s.ClockSettle).Unix()
	return floorDiv(seconds, rotation)
}

func floorDiv(value, divisor int64) int64 {
	result := value / divisor
	if value%divisor < 0 {
		result--
	}
	return result
}

// Select deterministically chooses either a synchronized matching pair or a
// local line and then adds a real current track when available.
func (c *Catalog) Select(schedule Schedule, role Role, now time.Time, tracks []MusicTrack, extras []Message) (Selection, error) {
	if c == nil || !validRole(role) {
		return Selection{}, errors.New("presence role or catalog is invalid")
	}
	window := schedule.WindowID(now)
	active := schedule.ActiveCategories(now)
	pairs := make([]Pair, 0)
	solos := make([]Message, 0)
	for _, category := range active {
		pairs = append(pairs, c.pairs[category]...)
		solos = append(solos, c.solos[category][role]...)
	}
	if len(pairs) == 0 || len(solos) == 0 {
		return Selection{}, errors.New("active presence catalog pool is empty")
	}
	selection := Selection{Version: c.version, Digest: c.digest, WindowID: window,
		Category: strings.Join(active, "+")}
	if StableHash("decision|"+strconv.FormatInt(window, 10))%4 == 0 {
		pair := c.pickPair(pairs, window)
		selection.PairID, selection.Matching = pair.ID, true
		selection.Activity = Activity{Type: pair.Type, Text: pair.Tori}
		if role == RoleMidnightNeko {
			selection.Activity.Text = pair.Midnight
		}
	} else {
		message := c.pickSolo(solos, window, role)
		if len(extras) > 0 && StableHash("extra|"+string(role)+"|"+strconv.FormatInt(window, 10))%4 == 0 {
			message = extras[StableHash("extra-pick|"+strconv.FormatInt(window, 10))%uint64(len(extras))]
		}
		selection.Activity = Activity{Type: message.Type, Text: message.Text}
	}
	if selection.Activity.Type == "" || !validActivityType(selection.Activity.Type) {
		selection.Activity.Type = "custom"
	}
	selection.Activity.Text = sanitize(selection.Activity.Text)
	if len(tracks) > 0 {
		if track, found := ChooseMusicTrack(tracks, window); found {
			selection.MusicGuildID = track.GuildID
			selection.Activity.Type = "custom"
			selection.Activity.Text = RenderMusic(track, selection.Activity.Text)
		}
	}
	selection.Activity.Text = TruncateCodePoints(selection.Activity.Text, MaxActivityCodePoints)
	return selection, nil
}

func (c *Catalog) pickPair(pairs []Pair, window int64) Pair {
	total := uint64(0)
	for _, pair := range pairs {
		total += uint64(pair.Weight)
	}
	if total == 0 {
		return pairs[0]
	}
	index := StableHash("pair|"+strconv.FormatInt(window, 10)) % total
	for _, pair := range pairs {
		if index < uint64(pair.Weight) {
			return pair
		}
		index -= uint64(pair.Weight)
	}
	return pairs[0]
}

func (c *Catalog) pickSolo(solos []Message, window int64, role Role) Message {
	index := StableHash("solo|"+string(role)+"|"+strconv.FormatInt(window, 10)) % uint64(len(solos))
	return solos[index]
}

// StableHash is the shared FNV-1a-64 algorithm used by Go and C++.
func StableHash(value string) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(value))
	return hash.Sum64()
}

func ChooseMusicTrack(tracks []MusicTrack, window int64) (MusicTrack, bool) {
	eligible := make([]MusicTrack, 0, len(tracks))
	for _, track := range tracks {
		if strings.TrimSpace(track.GuildID) != "" && strings.TrimSpace(track.Title) != "" {
			eligible = append(eligible, track)
		}
	}
	if len(eligible) == 0 {
		return MusicTrack{}, false
	}
	sort.Slice(eligible, func(i, j int) bool { return eligible[i].GuildID < eligible[j].GuildID })
	index := StableHash("music|"+strconv.FormatInt(window, 10)) % uint64(len(eligible))
	return eligible[index], true
}

func RenderMusic(track MusicTrack, comment string) string {
	title := TruncateCodePoints(sanitize(track.Title), 48)
	artist := TruncateCodePoints(sanitize(track.Artist), 30)
	comment = TruncateCodePoints(sanitize(comment), 44)
	prefix := title
	if artist != "" {
		prefix += " – " + artist
	}
	return TruncateCodePoints(prefix+" | "+comment, MaxActivityCodePoints)
}

func sanitize(value string) string {
	var out strings.Builder
	for _, r := range value {
		if unicode.IsControl(r) {
			continue
		}
		if r == '@' {
			out.WriteString("@\u200b")
			continue
		}
		out.WriteRune(r)
	}
	return strings.TrimSpace(out.String())
}

func TruncateCodePoints(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	if limit == 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}
