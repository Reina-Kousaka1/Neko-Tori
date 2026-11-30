package music

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
)

type backendFake struct {
	voice     map[string]string
	started   map[string][]Track
	paused    map[string]bool
	volumes   map[string]uint8
	positions map[string]time.Duration
	joined    map[string]string
	searchErr error
	startErr  error
}

func TestPlaybackIDMetadataIsBoundedAndValidated(t *testing.T) {
	if got := playbackIDFromUserData(json.RawMessage(`{"playback_id":"play-42"}`)); got != "play-42" {
		t.Fatalf("playback ID=%q", got)
	}
	for _, raw := range []json.RawMessage{nil, []byte("not-json"), []byte(`{"playback_id":""}`),
		[]byte(`{"playback_id":"` + strings.Repeat("x", 65) + `"}`)} {
		if got := playbackIDFromUserData(raw); got != "" {
			t.Errorf("invalid user data returned playback ID %q", got)
		}
	}
}

func TestGuildOperationLocksAreReleasedForLaterServers(t *testing.T) {
	backend := newBackendFake()
	service, err := NewService(backend)
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(1); id <= MaxActiveGuilds+1; id++ {
		guildID := fmt.Sprintf("%018d", id)
		unlock, ok := service.lockGuild(guildID)
		if !ok {
			t.Fatalf("guild lock %d was rejected after prior activity", id)
		}
		unlock()
	}
	if len(service.locks) != 0 {
		t.Fatalf("released guild locks remain cached: %d", len(service.locks))
	}
}

func newBackendFake() *backendFake {
	return &backendFake{voice: make(map[string]string), started: make(map[string][]Track), paused: make(map[string]bool),
		volumes: make(map[string]uint8), positions: make(map[string]time.Duration), joined: make(map[string]string)}
}

func (b *backendFake) Search(_ context.Context, query string) (Track, error) {
	if b.searchErr != nil {
		return Track{}, b.searchErr
	}
	return Track{Encoded: "encoded-" + query, Title: query, URI: "https://music.example/track", Duration: 3 * time.Minute}, nil
}

type playlistBackendFake struct {
	*backendFake
	tracks    []Track
	truncated bool
}

func (b *playlistBackendFake) SearchTracks(context.Context, string) ([]Track, bool, error) {
	if b.searchErr != nil {
		return nil, false, b.searchErr
	}
	return append([]Track(nil), b.tracks...), b.truncated, nil
}
func (b *backendFake) BotVoiceChannel(guildID string) string { return b.voice[guildID] }
func (b *backendFake) Join(_ context.Context, guildID, channelID string) error {
	b.voice[guildID], b.joined[guildID] = channelID, channelID
	return nil
}
func (b *backendFake) Start(_ context.Context, guildID string, track Track) error {
	if b.startErr != nil {
		return b.startErr
	}
	b.started[guildID] = append(b.started[guildID], track)
	return nil
}
func (b *backendFake) Pause(_ context.Context, guildID string, paused bool) error {
	b.paused[guildID] = paused
	return nil
}
func (b *backendFake) SetVolume(_ context.Context, guildID string, volume uint8) error {
	b.volumes[guildID] = volume
	return nil
}
func (b *backendFake) Seek(_ context.Context, guildID string, position time.Duration) error {
	b.positions[guildID] = position
	return nil
}
func (*backendFake) StopTrack(context.Context, string) error { return nil }
func (b *backendFake) Leave(_ context.Context, guildID string) error {
	delete(b.voice, guildID)
	return nil
}

func invokeMusic(t *testing.T, service *Service, guild, user, voice, action string, args ...string) string {
	t.Helper()
	response, err := service.ExecuteMusic(context.Background(), commands.Invocation{GuildID: guild, UserID: user, VoiceChannelID: voice}, action, args)
	if err != nil {
		t.Fatalf("ExecuteMusic(%s) error: %v", action, err)
	}
	return response
}

func TestServiceRequiresVoiceAndSerializesPlaybackPerGuild(t *testing.T) {
	backend := newBackendFake()
	service, err := NewService(backend)
	if err != nil {
		t.Fatal(err)
	}
	if response := invokeMusic(t, service, "111111111111111111", "222222222222222222", "", "play", "a song"); response == "" || backend.joined["111111111111111111"] != "" {
		t.Fatalf("play without voice response=%q joined=%v", response, backend.joined)
	}
	guild := "111111111111111111"
	user := "222222222222222222"
	if response := invokeMusic(t, service, guild, user, "333333333333333333", "play", "a lovely song"); response == "" {
		t.Fatal("play response is empty")
	}
	if backend.joined[guild] != "333333333333333333" || len(backend.started[guild]) != 1 || backend.started[guild][0].Title != "a lovely song" {
		t.Fatalf("first playback joined=%q started=%+v", backend.joined[guild], backend.started[guild])
	}
	invokeMusic(t, service, guild, user, "333333333333333333", "play", "next song")
	if len(backend.started[guild]) != 1 {
		t.Fatalf("queued track started early: %+v", backend.started[guild])
	}
	firstID := backend.started[guild][0].PlaybackID
	if err := service.TrackEnded(context.Background(), guild, firstID); err != nil {
		t.Fatal(err)
	}
	if len(backend.started[guild]) != 2 || backend.started[guild][1].Title != "next song" {
		t.Fatalf("next track did not start: %+v", backend.started[guild])
	}
	if err := service.TrackEnded(context.Background(), guild, firstID); err != nil {
		t.Fatal(err)
	}
	if len(backend.started[guild]) != 2 {
		t.Fatalf("duplicate end event advanced queue: %+v", backend.started[guild])
	}
}

func TestServiceQueuesSpotifyPlaylistInOrderAndHonorsCap(t *testing.T) {
	base := newBackendFake()
	backend := &playlistBackendFake{backendFake: base, tracks: []Track{
		{Encoded: "encoded-one", Title: "one", URI: "https://music.example/one", Duration: time.Minute},
		{Encoded: "encoded-two", Title: "two", URI: "https://music.example/two", Duration: time.Minute},
		{Encoded: "encoded-three", Title: "three", URI: "https://music.example/three", Duration: time.Minute},
	}}
	service, err := NewService(backend)
	if err != nil {
		t.Fatal(err)
	}
	guild, user, voice := "111111111111111111", "222222222222222222", "333333333333333333"
	response := invokeMusic(t, service, guild, user, voice, "play", "https://open.spotify.com/playlist/example")
	if response != "The first track is playing; 2 more playlist tracks are queued." {
		t.Fatalf("playlist play response=%q", response)
	}
	if len(base.started[guild]) != 1 || base.started[guild][0].Title != "one" || base.joined[guild] != voice {
		t.Fatalf("playlist start=%+v joined=%q", base.started[guild], base.joined[guild])
	}
	state, err := service.queues.Snapshot(guild)
	if err != nil || len(state.Upcoming) != 2 || state.Upcoming[0].Title != "two" || state.Upcoming[1].Title != "three" {
		t.Fatalf("playlist queue=%+v err=%v", state, err)
	}
	if err := service.TrackEnded(context.Background(), guild, state.Current.PlaybackID); err != nil {
		t.Fatal(err)
	}
	if len(base.started[guild]) != 2 || base.started[guild][1].Title != "two" {
		t.Fatalf("playlist did not advance in order: %+v", base.started[guild])
	}

	otherGuild := "444444444444444444"
	backend.truncated = true
	backend.tracks = make([]Track, MaxQueueTracks)
	for i := range backend.tracks {
		backend.tracks[i] = Track{Encoded: fmt.Sprintf("encoded-%d", i), Title: fmt.Sprintf("track-%d", i),
			URI: fmt.Sprintf("https://music.example/track-%d", i), Duration: time.Minute}
	}
	response = invokeMusic(t, service, otherGuild, user, voice, "play", "https://open.spotify.com/playlist/large")
	if response != "The first track is playing; 49 more are queued. The playlist was capped at 50 tracks." {
		t.Fatalf("truncated playlist response=%q", response)
	}
}

func TestServiceRestrictsControlsToSameVoiceChannel(t *testing.T) {
	backend := newBackendFake()
	service, _ := NewService(backend)
	guild, user := "111111111111111111", "222222222222222222"
	backend.voice[guild] = "333333333333333333"
	invokeMusic(t, service, guild, user, "333333333333333333", "play", "song")
	if got := invokeMusic(t, service, guild, user, "444444444444444444", "pause"); got != "Join the same voice channel as the orchestra to control playback." {
		t.Fatalf("wrong-channel pause response=%q", got)
	}
	if backend.paused[guild] {
		t.Fatal("wrong-channel user paused playback")
	}
	invokeMusic(t, service, guild, user, "333333333333333333", "pause")
	if !backend.paused[guild] {
		t.Fatal("same-channel pause was not applied")
	}
	invokeMusic(t, service, guild, user, "333333333333333333", "volume", "65")
	if backend.volumes[guild] != 65 {
		t.Fatalf("volume=%d, want 65", backend.volumes[guild])
	}
}

func TestServiceGuildStateDoesNotLeakAndBackendErrorsStaySafe(t *testing.T) {
	backend := newBackendFake()
	service, _ := NewService(backend)
	guild1, guild2 := "111111111111111111", "222222222222222222"
	user1, user2, voice := "333333333333333333", "444444444444444444", "555555555555555555"
	backend.voice[guild1], backend.voice[guild2] = voice, voice
	invokeMusic(t, service, guild1, user1, voice, "play", "first")
	invokeMusic(t, service, guild2, user2, voice, "play", "second")
	if got := invokeMusic(t, service, guild1, user1, voice, "nowplaying"); got != "Now playing: **first**." {
		t.Fatalf("guild one nowplaying=%q", got)
	}
	if got := invokeMusic(t, service, guild2, user2, voice, "nowplaying"); got != "Now playing: **second**." {
		t.Fatalf("guild two nowplaying=%q", got)
	}
	backend.searchErr = errors.New("synthetic backend failure")
	if got := invokeMusic(t, service, "666666666666666666", user1, voice, "play", "failed"); got != "I couldn't find that track right now." {
		t.Fatalf("backend failure leaked or misreported: %q", got)
	}
}

func TestQueueControlsRepeatSeekAndUpcomingEdits(t *testing.T) {
	backend := newBackendFake()
	service, err := NewService(backend)
	if err != nil {
		t.Fatal(err)
	}
	guild, user, voice := "111111111111111111", "222222222222222222", "333333333333333333"
	backend.voice[guild] = voice
	for _, title := range []string{"first", "second", "third", "fourth"} {
		invokeMusic(t, service, guild, user, voice, "play", title)
	}
	if response := invokeMusic(t, service, guild, user, voice, "seek", "1:30"); response != "We have moved to 1m30s in the current track." || backend.positions[guild] != 90*time.Second {
		t.Fatalf("seek response=%q position=%v", response, backend.positions[guild])
	}
	if response := invokeMusic(t, service, guild, user, voice, "seek", "3:00"); response != "That position is outside the current track." {
		t.Fatalf("out-of-range seek response=%q", response)
	}
	if response := invokeMusic(t, service, guild, user, voice, "repeat", "one"); response != "Repeat mode is now **one**." {
		t.Fatalf("repeat response=%q", response)
	}
	before, err := service.queues.Snapshot(guild)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.TrackEnded(context.Background(), guild, before.Current.PlaybackID); err != nil {
		t.Fatal(err)
	}
	after, err := service.queues.Snapshot(guild)
	if err != nil || after.Current.Title != before.Current.Title || after.Current.PlaybackID == before.Current.PlaybackID {
		t.Fatalf("repeat-one state before=%+v after=%+v err=%v", before, after, err)
	}
	if err := service.TrackEnded(context.Background(), guild, before.Current.PlaybackID); err != nil {
		t.Fatal(err)
	}
	if len(backend.started[guild]) != 2 {
		t.Fatalf("stale repeated end event started another track: %+v", backend.started[guild])
	}
	invokeMusic(t, service, guild, user, voice, "repeat", "all")
	if err := service.queues.MoveUpcoming(guild, 2, 0); err != nil {
		t.Fatal(err)
	}
	state, err := service.queues.Snapshot(guild)
	if err != nil || state.Upcoming[0].Title != "fourth" {
		t.Fatalf("move state=%+v err=%v", state, err)
	}
	removed := invokeMusic(t, service, guild, user, voice, "remove", "2")
	if removed != "Removed **second** from this server's queue." {
		t.Fatalf("remove response=%q", removed)
	}
	if response := invokeMusic(t, service, guild, user, voice, "shuffle"); response == "" {
		t.Fatal("shuffle returned empty response")
	}
	if response := invokeMusic(t, service, guild, user, voice, "clear"); response != "The current track will finish; the rest of this server's queue is clear." {
		t.Fatalf("clear response=%q", response)
	}
	state, err = service.queues.Snapshot(guild)
	if err != nil || len(state.Upcoming) != 0 || state.Repeat != RepeatAll {
		t.Fatalf("clear state=%+v err=%v", state, err)
	}
	if err := service.TrackEnded(context.Background(), guild, state.Current.PlaybackID); err != nil {
		t.Fatal(err)
	}
	repeated, err := service.queues.Snapshot(guild)
	if err != nil || repeated.Current.Title != state.Current.Title || repeated.Current.PlaybackID == state.Current.PlaybackID {
		t.Fatalf("repeat-all single-track state=%+v err=%v", repeated, err)
	}
}

func TestSeekPositionParsingIsBounded(t *testing.T) {
	for _, test := range []struct {
		input string
		want  time.Duration
		valid bool
	}{
		{"0", 0, true}, {"90", 90 * time.Second, true}, {"1:30", 90 * time.Second, true},
		{"1:02:30", 3750 * time.Second, true}, {"1:60", 0, false}, {"-1", 0, false},
		{"1:2:3:4", 0, false}, {"99999999999999999", 0, false}, {"2147483647:00:00", 0, false},
	} {
		got, valid := parseSeekPosition(test.input, 2*time.Hour)
		if valid != test.valid || (valid && got != test.want) {
			t.Errorf("parseSeekPosition(%q)=(%v,%v), want (%v,%v)", test.input, got, valid, test.want, test.valid)
		}
	}
	if _, valid := parseSeekPosition("2:00", 2*time.Minute); valid {
		t.Fatal("seek at or beyond track end was accepted")
	}
}

func TestPlayerDisconnectClearsOnlyThatGuildQueue(t *testing.T) {
	backend := newBackendFake()
	service, _ := NewService(backend)
	guild1, guild2 := "111111111111111111", "222222222222222222"
	user, voice := "333333333333333333", "444444444444444444"
	backend.voice[guild1], backend.voice[guild2] = voice, voice
	invokeMusic(t, service, guild1, user, voice, "play", "first")
	invokeMusic(t, service, guild2, user, voice, "play", "second")

	service.PlayerDisconnected(context.Background(), guild1)
	if _, err := service.queues.Snapshot(guild1); !errors.Is(err, ErrNoPlayer) {
		t.Fatalf("disconnected guild queue remains: %v", err)
	}
	if state, err := service.queues.Snapshot(guild2); err != nil || state.Current.Title != "second" {
		t.Fatalf("other guild queue changed: state=%+v err=%v", state, err)
	}
}

func TestDisconnectEventClearsQueueEvenWhenLavalinkIsUnavailable(t *testing.T) {
	backend := newBackendFake()
	service, _ := NewService(backend)
	guild, user, voice := "111111111111111111", "222222222222222222", "333333333333333333"
	backend.voice[guild] = voice
	invokeMusic(t, service, guild, user, voice, "play", "synthetic track")

	// Exercise the event ordering directly: disconnect cleanup must happen
	// before checking Lavalink readiness or node availability.
	adapter := &DisGoLinkBackend{service: service}
	adapter.handleEvent(context.Background(), lavalinkEvent{kind: eventPlayerDisconnect, guildID: 111111111111111111})
	if _, err := service.queues.Snapshot(guild); !errors.Is(err, ErrNoPlayer) {
		t.Fatalf("queue was retained after a player-disconnect event: %v", err)
	}
}
