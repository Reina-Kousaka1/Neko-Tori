package music

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func sampleTrack(name string) Track {
	return Track{Encoded: "opaque-track-" + name, Title: name, URI: "https://music.example/" + name,
		Duration: 3 * time.Minute, RequestedBy: "123456789012345678"}
}

func TestQueueIsGuildScopedAndIgnoresDuplicateEndEvents(t *testing.T) {
	manager := NewManager()
	first, start, err := manager.Enqueue("111111111111111111", sampleTrack("first"))
	if err != nil || !start || first.PlaybackID == "" {
		t.Fatalf("first enqueue=%+v start=%v err=%v", first, start, err)
	}
	second, start, err := manager.Enqueue("111111111111111111", sampleTrack("second"))
	if err != nil || start || second.PlaybackID == "" || first.PlaybackID == second.PlaybackID {
		t.Fatalf("second enqueue=%+v start=%v err=%v", second, start, err)
	}
	otherGuild, start, err := manager.Enqueue("222222222222222222", sampleTrack("other"))
	if err != nil || !start {
		t.Fatalf("other guild enqueue=%+v start=%v err=%v", otherGuild, start, err)
	}
	next, advanced, err := manager.Complete("111111111111111111", first.PlaybackID)
	if err != nil || !advanced || next.Title != second.Title || next.PlaybackID == second.PlaybackID {
		t.Fatalf("advance=%+v advanced=%v err=%v", next, advanced, err)
	}
	if _, advanced, err := manager.Complete("111111111111111111", first.PlaybackID); err != nil || advanced {
		t.Fatalf("duplicate old end advanced=%v err=%v", advanced, err)
	}
	firstState, err := manager.Snapshot("111111111111111111")
	if err != nil || firstState.Current == nil || firstState.Current.PlaybackID != next.PlaybackID || len(firstState.Upcoming) != 0 {
		t.Fatalf("first guild snapshot=%+v err=%v", firstState, err)
	}
	otherState, err := manager.Snapshot("222222222222222222")
	if err != nil || otherState.Current == nil || otherState.Current.PlaybackID != otherGuild.PlaybackID {
		t.Fatalf("other guild snapshot=%+v err=%v", otherState, err)
	}
}

func TestPresenceSnapshotIsSortedAndExcludesPausedGuilds(t *testing.T) {
	manager := NewManager()
	first := sampleTrack("first")
	first.Artist = "Artist One"
	second := sampleTrack("second")
	second.Artist = "Artist Two"
	if _, _, err := manager.Enqueue("222222222222222222", second); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.Enqueue("111111111111111111", first); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.PresenceSnapshot()
	if len(snapshot) != 2 || snapshot[0].GuildID != "111111111111111111" ||
		snapshot[0].Title != first.Title || snapshot[0].Artist != first.Artist ||
		snapshot[1].GuildID != "222222222222222222" || snapshot[1].Artist != second.Artist {
		t.Fatalf("presence tracks are not a sorted metadata snapshot: %+v", snapshot)
	}
	if err := manager.SetPaused("111111111111111111", true); err != nil {
		t.Fatal(err)
	}
	snapshot = manager.PresenceSnapshot()
	if len(snapshot) != 1 || snapshot[0].GuildID != "222222222222222222" {
		t.Fatalf("paused music should not be advertised: %+v", snapshot)
	}
}

func TestQueueBoundsConcurrencyAndControls(t *testing.T) {
	manager := NewManager()
	const count = MaxQueueTracks + 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted, rejected := 0, 0
	for i := range count {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := manager.Enqueue("333333333333333333", sampleTrack(fmt.Sprintf("track-%d", i)))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				accepted++
			} else if errors.Is(err, ErrQueueFull) {
				rejected++
			} else {
				t.Errorf("enqueue error=%v", err)
			}
		}(i)
	}
	wg.Wait()
	if accepted != MaxQueueTracks || rejected != count-MaxQueueTracks {
		t.Fatalf("accepted=%d rejected=%d", accepted, rejected)
	}
	state, err := manager.Snapshot("333333333333333333")
	if err != nil || state.Current == nil || len(state.Upcoming) != MaxQueueTracks-1 || state.Volume != 100 {
		t.Fatalf("bounded snapshot=%+v err=%v", state, err)
	}
	if err := manager.SetPaused("333333333333333333", true); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetVolume("333333333333333333", 75); err != nil {
		t.Fatal(err)
	}
	state, err = manager.Snapshot("333333333333333333")
	if err != nil || !state.Paused || state.Volume != 75 {
		t.Fatalf("updated controls=%+v err=%v", state, err)
	}
	if err := manager.SetVolume("333333333333333333", 101); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid volume error=%v", err)
	}
	if err := manager.Stop("333333333333333333"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Snapshot("333333333333333333"); !errors.Is(err, ErrNoPlayer) {
		t.Fatalf("snapshot after stop error=%v", err)
	}
}

func TestTrackValidationAndMentionNeutralization(t *testing.T) {
	manager := NewManager()
	track := sampleTrack("@everyone's song")
	result, _, err := manager.Enqueue("444444444444444444", track)
	if err != nil || result.Title != "@\u200beveryone's song" {
		t.Fatalf("safe track title=%q err=%v", result.Title, err)
	}
	unsafe := sampleTrack("invalid")
	unsafe.URI = "javascript:alert(1)"
	if _, _, err := manager.Enqueue("444444444444444444", unsafe); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("unsafe URI error=%v", err)
	}
}

func TestEnqueueManyIsAtomicAndPreservesPlaylistOrder(t *testing.T) {
	manager := NewManager()
	tracks := []Track{sampleTrack("first"), sampleTrack("@everyone second"), sampleTrack("third")}
	queued, start, err := manager.EnqueueMany("555555555555555555", tracks)
	if err != nil || !start || len(queued) != 3 || queued[0].Title != "first" ||
		queued[1].Title != "@\u200beveryone second" || queued[2].Title != "third" {
		t.Fatalf("playlist enqueue=%+v start=%v err=%v", queued, start, err)
	}
	state, err := manager.Snapshot("555555555555555555")
	if err != nil || state.Current.Title != "first" || len(state.Upcoming) != 2 ||
		state.Upcoming[0].Title != "@\u200beveryone second" || state.Upcoming[1].Title != "third" {
		t.Fatalf("playlist snapshot=%+v err=%v", state, err)
	}

	full := make([]Track, MaxQueueTracks-1)
	for i := range full {
		full[i] = sampleTrack(fmt.Sprintf("filler-%d", i))
	}
	if _, _, err := manager.EnqueueMany("666666666666666666", full); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.EnqueueMany("666666666666666666", []Track{sampleTrack("would-fit"), sampleTrack("would-overflow")}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("partly fitting playlist enqueue error=%v", err)
	}
	after, err := manager.Snapshot("666666666666666666")
	if err != nil || queueSize(&guildQueue{current: after.Current, upcoming: after.Upcoming}) != MaxQueueTracks-1 {
		t.Fatalf("failed playlist enqueue changed queue: size=%d err=%v", queueSize(&guildQueue{current: after.Current, upcoming: after.Upcoming}), err)
	}
}
