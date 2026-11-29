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
