package presence

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func testSchedule(t *testing.T, settle time.Duration) Schedule {
	t.Helper()
	values := map[string]string{"SISTER_PRESENCE_CLOCK_TOLERANCE_SECONDS": strings.TrimSuffix(settle.String(), "s")}
	schedule, err := LoadSchedule(func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	return schedule
}

func TestEmbeddedCatalogIsPinnedAndComplete(t *testing.T) {
	catalog, err := LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if catalog.version != Version || catalog.digest != expectedCatalogDigest {
		t.Fatalf("catalog version/digest = %s/%016x", catalog.version, catalog.digest)
	}
	for _, category := range categories {
		want := 10
		if category == "standard" {
			want = 20
		}
		for _, role := range []Role{RoleNekoTori, RoleMidnightNeko} {
			if got := len(catalog.solos[category][role]); got != want {
				t.Errorf("%s/%s solo count = %d, want %d", category, role, got, want)
			}
		}
		pairs := 5
		if category == "standard" {
			pairs = 10
		}
		if got := len(catalog.pairs[category]); got != pairs {
			t.Errorf("%s pair count = %d, want %d", category, got, pairs)
		}
	}
}

func TestCatalogRejectsInvalidEntriesAndChangesDigest(t *testing.T) {
	if _, err := ParseCatalog("VERSION\t" + Version + "\nSOLO\tstandard\tx\tneko-tori\tcustom\tbad\n"); err == nil {
		t.Fatal("incomplete catalog was accepted")
	}
	changed := strings.Replace(embeddedCatalog, "innocent sister", "angelic sister", 1)
	catalog, err := ParseCatalog(changed)
	if err != nil {
		t.Fatal(err)
	}
	if catalog.digest == expectedCatalogDigest {
		t.Fatal("modified text did not change the pinned catalog digest")
	}
}

func TestSeasonalCalendarBoundariesAndOverlap(t *testing.T) {
	schedule := testSchedule(t, 0)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		at   time.Time
		want []string
	}{
		{"spring start inclusive", time.Date(2024, 3, 1, 0, 0, 0, 0, berlin), []string{"standard", "spring"}},
		{"spring end exclusive", time.Date(2024, 6, 1, 0, 0, 0, 0, berlin), []string{"standard", "summer"}},
		{"autumn", time.Date(2024, 11, 30, 23, 59, 59, 0, berlin), []string{"standard", "autumn"}},
		{"winter start", time.Date(2024, 12, 1, 0, 0, 0, 0, berlin), []string{"standard", "winter"}},
		{"christmas begins", time.Date(2024, 12, 24, 0, 0, 0, 0, berlin), []string{"standard", "winter", "christmas"}},
		{"christmas last day", time.Date(2024, 12, 26, 23, 59, 59, 0, berlin), []string{"standard", "winter", "christmas"}},
		{"christmas end exclusive", time.Date(2024, 12, 27, 0, 0, 0, 0, berlin), []string{"standard", "winter"}},
		{"new year starts", time.Date(2024, 12, 30, 0, 0, 0, 0, berlin), []string{"standard", "winter", "new-year"}},
		{"new year spans year", time.Date(2025, 1, 1, 12, 0, 0, 0, berlin), []string{"standard", "winter", "new-year"}},
		{"new year end exclusive", time.Date(2025, 1, 2, 0, 0, 0, 0, berlin), []string{"standard", "winter"}},
		{"leap day remains winter", time.Date(2024, 2, 29, 12, 0, 0, 0, berlin), []string{"standard", "winter"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := schedule.ActiveCategories(test.at)
			if strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Fatalf("categories = %v, want %v", got, test.want)
			}
		})
	}
}

func TestClockSettleAndRotationWindowEdges(t *testing.T) {
	schedule := testSchedule(t, DefaultClockSettle)
	epoch := time.Unix(0, 0)
	if got := schedule.WindowID(epoch.Add(124 * time.Second)); got != 0 {
		t.Fatalf("window before settled edge = %d, want 0", got)
	}
	if got := schedule.WindowID(epoch.Add(125 * time.Second)); got != 1 {
		t.Fatalf("window at settled edge = %d, want 1", got)
	}
	if schedule.Rotation != RotationInterval || schedule.TimeZone != "Europe/Berlin" {
		t.Fatalf("defaults = rotation %s, zone %s", schedule.Rotation, schedule.TimeZone)
	}
}

func TestBerlinDSTTransitionAndYearBoundary(t *testing.T) {
	schedule := testSchedule(t, 0)
	before := time.Date(2024, 3, 31, 0, 59, 0, 0, time.UTC)
	after := time.Date(2024, 3, 31, 1, 1, 0, 0, time.UTC)
	if got := before.In(schedule.location).Format("15:04 -0700"); got != "01:59 +0100" {
		t.Fatalf("pre-DST local time = %s", got)
	}
	if got := after.In(schedule.location).Format("15:04 -0700"); got != "03:01 +0200" {
		t.Fatalf("post-DST local time = %s", got)
	}
	if strings.Join(schedule.ActiveCategories(after), ",") != "standard,spring" {
		t.Fatalf("DST transition changed seasonal selection: %v", schedule.ActiveCategories(after))
	}
	newYear := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	if got := schedule.ActiveCategories(newYear); strings.Join(got, ",") != "standard,winter,new-year" {
		t.Fatalf("year transition categories = %v", got)
	}
}

func TestMatchingSelectionIsDeterministicAndMirrored(t *testing.T) {
	catalog, err := LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	schedule := testSchedule(t, 0)
	base := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)
	for offset := int64(0); offset < 1000; offset++ {
		at := base.Add(time.Duration(offset*120) * time.Second)
		tori, err := catalog.Select(schedule, RoleNekoTori, at, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		midnight, err := catalog.Select(schedule, RoleMidnightNeko, at, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tori.WindowID != midnight.WindowID || tori.Matching != midnight.Matching {
			t.Fatalf("roles diverged for window %d: %+v %+v", tori.WindowID, tori, midnight)
		}
		if tori.Matching {
			if tori.PairID != midnight.PairID || tori.Activity.Text == midnight.Activity.Text {
				t.Fatalf("matching pair diverged: %+v %+v", tori, midnight)
			}
			return
		}
	}
	t.Fatal("no matching window found in sample")
}

func TestMusicSelectionRotationAndRendering(t *testing.T) {
	tracks := []MusicTrack{{GuildID: "20", Title: "Song B", Artist: "Artist B"},
		{GuildID: "10", Title: "Song A", Artist: "Artist A"}, {GuildID: "30", Title: "Song C"}}
	reversed := []MusicTrack{tracks[2], tracks[1], tracks[0]}
	counts := map[string]int{}
	for window := int64(0); window < 900; window++ {
		first, ok := ChooseMusicTrack(tracks, window)
		if !ok {
			t.Fatal("eligible music tracks were ignored")
		}
		second, ok := ChooseMusicTrack(reversed, window)
		if !ok || first.GuildID != second.GuildID {
			t.Fatalf("selection depends on input order for window %d", window)
		}
		counts[first.GuildID]++
	}
	minCount, maxCount := 900, 0
	for _, count := range counts {
		if count < minCount {
			minCount = count
		}
		if count > maxCount {
			maxCount = count
		}
	}
	if len(counts) != 3 || maxCount-minCount > 100 {
		t.Fatalf("guild music rotation is not reasonably balanced: %v", counts)
	}
	text := RenderMusic(MusicTrack{Title: "A very long title @everyone " + strings.Repeat("🎵", 80),
		Artist: "Artist"}, "Sister status")
	if utf8CodePoints(text) > MaxActivityCodePoints || strings.Contains(text, "@everyone") ||
		!strings.Contains(text, " – Artist | Sister status") {
		t.Fatalf("unsafe or malformed rendered music status: %q", text)
	}
	if _, ok := ChooseMusicTrack([]MusicTrack{{GuildID: "1", Title: "  "}}, 1); ok {
		t.Fatal("blank tracks should be ineligible")
	}
}

func TestWorkerWaitsForReadyAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{}, 2)
	done := make(chan struct{})
	var updates atomic.Int32
	var readyState atomic.Bool
	var errorsSeen atomic.Int32
	go Run(ctx, ready, WorkerOptions{Schedule: testSchedule(t, 0), Role: RoleNekoTori,
		Ready: readyState.Load, PollInterval: 5 * time.Millisecond, MinimumGap: time.Second,
		Update:  func(Activity) error { updates.Add(1); return nil },
		OnError: func(error) { errorsSeen.Add(1) }}, done)
	time.Sleep(20 * time.Millisecond)
	if updates.Load() != 0 {
		t.Fatal("presence was updated before Gateway READY")
	}
	readyState.Store(true)
	ready <- struct{}{}
	select {
	case <-time.After(time.Second):
		t.Fatal("presence was not applied after READY")
	case <-func() chan struct{} {
		updated := make(chan struct{})
		go func() {
			for updates.Load() == 0 {
				time.Sleep(time.Millisecond)
			}
			close(updated)
		}()
		return updated
	}():
	}
	ready <- struct{}{} // repeated READY/RESUMED is coalesced by the same worker
	time.Sleep(30 * time.Millisecond)
	if updates.Load() != 1 || errorsSeen.Load() != 0 {
		t.Fatalf("updates=%d errors=%d", updates.Load(), errorsSeen.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("presence worker did not stop after cancellation")
	}
}

func TestPresenceCallbacksCannotPanicRuntime(t *testing.T) {
	if _, err := callMusicTracks(func() []MusicTrack { panic("test") }); err == nil {
		t.Fatal("music callback panic was not recovered")
	}
	if err := callUpdate(func(Activity) error { panic("test") }, Activity{}); err == nil {
		t.Fatal("update callback panic was not recovered")
	}
	if _, err := callResolve(func(context.Context) ([]Message, error) { panic("test") }, context.Background()); err == nil {
		t.Fatal("resolver panic was not recovered")
	}
	if _, err := callClock(func() time.Time { panic("test") }); err == nil {
		t.Fatal("clock callback panic was not recovered")
	}
}

func utf8CodePoints(value string) int { return len([]rune(value)) }

func TestPinnedDigestRejectsChangedIDsOrderAndContent(t *testing.T) {
	changes := map[string]string{
		"ID":      strings.Replace(embeddedCatalog, "standard-01", "standard-001", 1),
		"content": strings.Replace(embeddedCatalog, "innocent sister", "angelic sister", 1),
	}
	lines := strings.Split(strings.TrimSuffix(embeddedCatalog, "\n"), "\n")
	lines[1], lines[2] = lines[2], lines[1]
	changes["row order"] = strings.Join(lines, "\n") + "\n"
	for name, changed := range changes {
		t.Run(name, func(t *testing.T) {
			if _, err := ParsePinnedCatalog(changed, expectedCatalogDigest); err == nil {
				t.Fatal("catalog with a changed ID, order, or content passed the pinned digest")
			}
		})
	}
	if _, err := ParsePinnedCatalog(embeddedCatalog, expectedCatalogDigest+1); err == nil {
		t.Fatal("mismatched build pin was accepted")
	}
}

func TestSharedProtocolVectors(t *testing.T) {
	// These exact vectors are duplicated in Midnight-Neko's presence tests.
	for seed, want := range map[string]uint64{
		"decision|17000000": 0xad1e2a83456b4831,
		"猫🌸":                0xf0087df0e8d143e2,
		"music|0":           0x22341f13d514e2f8,
	} {
		if got := StableHash(seed); got != want {
			t.Errorf("FNV-1a UTF-8(%q) = %016x, want %016x", seed, got, want)
		}
	}
	schedule := testSchedule(t, DefaultClockSettle)
	if got := schedule.WindowID(time.Unix(124, 0)); got != 0 {
		t.Errorf("window at 124 seconds = %d, want 0", got)
	}
	if got := schedule.WindowID(time.Unix(125, 0)); got != 1 {
		t.Errorf("window at 125 seconds = %d, want 1", got)
	}
	if slow, fast := schedule.WindowID(time.Unix(122, 0)), schedule.WindowID(time.Unix(128, 0)); slow == fast {
		t.Fatalf("6-second clock drift at a boundary unexpectedly agreed on window %d", slow)
	}
	catalog, err := LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	selection, err := catalog.Select(schedule, RoleNekoTori, time.Unix(1705320030, 0), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if selection.WindowID != 14211000 || !selection.Matching || selection.PairID != "standard-angel-01" {
		t.Fatalf("shared selection vector = window %d pair %q matching %v", selection.WindowID, selection.PairID, selection.Matching)
	}
	track, ok := ChooseMusicTrack([]MusicTrack{{GuildID: "30", Title: "C"}, {GuildID: "10", Title: "A"}, {GuildID: "20", Title: "B"}}, 0)
	if !ok || track.GuildID != "10" {
		t.Fatalf("shared music vector selected %q, want guild 10", track.GuildID)
	}
}

func TestDiscordGoCustomStatusSerialization(t *testing.T) {
	status := "Song – Artist | Schwesterstatus"
	payload, err := json.Marshal(discordgo.UpdateStatusData{Status: "online", Activities: []*discordgo.Activity{{
		Name: "Custom Status", Type: discordgo.ActivityTypeCustom, State: status,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Status     string           `json:"status"`
		Activities []map[string]any `json:"activities"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Status != "online" || len(decoded.Activities) != 1 ||
		decoded.Activities[0]["name"] != "Custom Status" || decoded.Activities[0]["type"] != float64(4) ||
		decoded.Activities[0]["state"] != status {
		t.Fatalf("DiscordGo custom status payload is malformed: %s", payload)
	}
	for _, key := range []string{"details", "url", "created_at", "timestamps", "emoji", "assets", "party", "secrets", "buttons"} {
		if _, exists := decoded.Activities[0][key]; exists {
			t.Errorf("DiscordGo custom status unexpectedly serialized %q: %s", key, payload)
		}
	}
}

func TestWorkerDoesNotRetryAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{}, 1)
	var updates atomic.Int32
	done := make(chan struct{})
	go Run(ctx, ready, WorkerOptions{Schedule: testSchedule(t, 0), Role: RoleNekoTori,
		PollInterval: time.Millisecond, RetryInitial: time.Millisecond, RetryMax: 2 * time.Millisecond,
		Update: func(Activity) error {
			if updates.Add(1) == 1 {
				cancel()
			}
			return errors.New("synthetic gateway failure")
		}}, done)
	ready <- struct{}{}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop after shutdown")
	}
	time.Sleep(20 * time.Millisecond)
	if got := updates.Load(); got != 1 {
		t.Fatalf("worker retried after shutdown: %d attempts", got)
	}
}

func TestWorkerStopsAfterBoundedRetryCount(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{}, 1)
	var updates atomic.Int32
	done := make(chan struct{})
	go Run(ctx, ready, WorkerOptions{Schedule: testSchedule(t, 0), Role: RoleNekoTori,
		PollInterval: time.Millisecond, RetryInitial: time.Millisecond, RetryMax: 2 * time.Millisecond,
		Update: func(Activity) error { updates.Add(1); return errors.New("synthetic gateway failure") }}, done)
	ready <- struct{}{}
	deadline := time.Now().Add(time.Second)
	for updates.Load() < 5 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := updates.Load(); got != 5 {
		t.Fatalf("worker made %d attempts, want the bounded maximum of 5", got)
	}
	time.Sleep(20 * time.Millisecond)
	if got := updates.Load(); got != 5 {
		t.Fatalf("worker kept retrying after the bounded retry limit: %d attempts", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop after cancellation")
	}
}

func TestWorkerTracksSongChangesWhileSisterIsOffline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{}, 1)
	done := make(chan struct{})
	activities := make(chan Activity, 2)
	var tracks atomic.Value
	tracks.Store([]MusicTrack{{GuildID: "1", Title: "First Track", Artist: "First Artist"}})
	var monotonic atomic.Int64
	go Run(ctx, ready, WorkerOptions{
		Schedule:       testSchedule(t, 0),
		Role:           RoleNekoTori,
		Clock:          func() time.Time { return time.Unix(1705320030, 0) },
		MonotonicClock: func() time.Duration { return time.Duration(monotonic.Load()) },
		PollInterval:   5 * time.Millisecond,
		MusicTracks: func() []MusicTrack {
			return append([]MusicTrack(nil), tracks.Load().([]MusicTrack)...)
		},
		Update: func(activity Activity) error {
			select {
			case activities <- activity:
				return nil
			default:
				return errors.New("unexpected duplicate presence update")
			}
		},
	}, done)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("independent presence worker did not stop")
		}
	}()
	ready <- struct{}{}
	var first Activity
	select {
	case first = <-activities:
	case <-time.After(time.Second):
		t.Fatal("presence did not start while the sister bot was offline")
	}
	if !strings.HasPrefix(first.Text, "First Track – First Artist |") {
		t.Fatalf("first music presence = %q", first.Text)
	}

	tracks.Store([]MusicTrack{{GuildID: "1", Title: "Second Track", Artist: "Second Artist"}})
	monotonic.Store(int64(20 * time.Second))
	select {
	case second := <-activities:
		if !strings.HasPrefix(second.Text, "Second Track – Second Artist |") {
			t.Fatalf("song change did not reach presence: %q", second.Text)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not observe the changed track after the Gateway update floor")
	}
}
func TestWorkerEnforcesTwentySecondGapEvenForGatewayReapply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{}, 2)
	done := make(chan struct{})
	var updates atomic.Int32
	var monotonicMillis atomic.Int64
	go Run(ctx, ready, WorkerOptions{Schedule: testSchedule(t, 0), Role: RoleNekoTori,
		PollInterval: time.Millisecond, MinimumGap: time.Second,
		Clock:          func() time.Time { return time.Unix(1705320030, 0) },
		MonotonicClock: func() time.Duration { return time.Duration(monotonicMillis.Load()) * time.Millisecond },
		Update:         func(Activity) error { updates.Add(1); return nil }}, done)
	ready <- struct{}{}
	deadline := time.Now().Add(time.Second)
	for updates.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if updates.Load() != 1 {
		t.Fatal("initial presence was not applied")
	}
	monotonicMillis.Store(19_000)
	ready <- struct{}{}
	time.Sleep(20 * time.Millisecond)
	if updates.Load() != 1 {
		t.Fatal("Gateway reapplication bypassed the 20-second update floor")
	}
	monotonicMillis.Store(20_000)
	ready <- struct{}{}
	deadline = time.Now().Add(time.Second)
	for updates.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if updates.Load() != 2 {
		t.Fatal("presence was not reapplied when the 20-second floor elapsed")
	}
	cancel()
	<-done
}
