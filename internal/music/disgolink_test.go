package music

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"
)

func TestDisGoLinkLocalProtocolLoadsAndAdvancesQueue(t *testing.T) {
	const guildID = "123456789012345678"
	var mu sync.Mutex
	var voiceConn *websocket.Conn
	var playerUpdates int
	var playerBodies [][]byte
	var loadRequests []string
	ready := make(chan struct{})
	updateSignals := make(chan struct{}, 8)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSyntheticLavalinkInfo(w, r, "synthetic-lavalink-password", 4, 2, 2, "") {
			return
		}
		if r.URL.Path == "/v4/websocket" {
			if r.Header.Get("Authorization") != "synthetic-lavalink-password" || r.Header.Get("User-Id") != guildID {
				http.Error(w, "unexpected synthetic handshake identity", http.StatusUnauthorized)
				return
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			mu.Lock()
			voiceConn = conn
			mu.Unlock()
			_ = conn.WriteJSON(map[string]any{"op": "ready", "resumed": false, "sessionId": "synthetic-session"})
			close(ready)
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		if r.URL.Path == "/v4/loadtracks" {
			query := r.URL.Query().Get("identifier")
			if query != "ytsearch:first" && query != "ytsearch:second" && query != "spsearch:tea party" &&
				query != "https://open.spotify.com/track/0eG08cBeKk0mzykKjw4hcQ" &&
				query != "https://open.spotify.com/playlist/example" &&
				query != "https://open.spotify.com/playlist/large" &&
				query != "https://open.spotify.com/playlist/oversized" {
				http.Error(w, "unexpected track query", http.StatusBadRequest)
				return
			}
			mu.Lock()
			loadRequests = append(loadRequests, query)
			mu.Unlock()
			if query == "https://open.spotify.com/playlist/example" {
				tracks := make([]map[string]any, 3)
				for i, title := range []string{"playlist-one", "playlist-two", "playlist-three"} {
					tracks[i] = map[string]any{"encoded": "opaque-" + title, "info": map[string]any{
						"title": title, "length": 60000, "uri": "https://music.example/" + title,
						"identifier": title, "sourceName": "youtube",
					}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"loadType": "playlist", "data": map[string]any{
					"info": map[string]any{"name": "Synthetic Spotify playlist", "selectedTrack": 0}, "tracks": tracks,
				}})
				return
			}
			if query == "https://open.spotify.com/playlist/large" {
				tracks := make([]map[string]any, MaxQueueTracks+3)
				for i := range tracks {
					title := fmt.Sprintf("large-%d", i)
					tracks[i] = map[string]any{"encoded": "opaque-" + title, "info": map[string]any{
						"title": title, "length": 60000, "uri": "https://music.example/" + title,
						"identifier": title, "sourceName": "youtube",
					}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"loadType": "playlist", "data": map[string]any{
					"info": map[string]any{"name": "Synthetic large playlist", "selectedTrack": 0}, "tracks": tracks,
				}})
				return
			}
			if query == "https://open.spotify.com/playlist/oversized" {
				_, _ = io.WriteString(w, strings.Repeat(" ", maxLavalinkLoadResponseBytes+1))
				return
			}
			title := strings.TrimPrefix(strings.TrimPrefix(query, "ytsearch:"), "spsearch:")
			if strings.HasPrefix(query, "https://open.spotify.com/") {
				title = "linked-track"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"loadType": "search", "data": []any{map[string]any{
				"encoded": "opaque-" + title, "info": map[string]any{"title": title, "length": 60000,
					"uri": "https://music.example/" + title, "identifier": title, "sourceName": "youtube"},
			}}})
			return
		}
		if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/players/") {
			body, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				http.Error(w, "unable to read synthetic player update", http.StatusBadRequest)
				return
			}
			mu.Lock()
			playerUpdates++
			playerBodies = append(playerBodies, body)
			mu.Unlock()
			updateSignals <- struct{}{}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		t.Fatal("DiscordGo test session initialization failed")
	}
	backend, err := NewDisGoLinkBackend(strings.TrimPrefix(server.URL, "http://"), "synthetic-lavalink-password", false, session)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	service, err := NewService(backend)
	if err != nil {
		t.Fatal(err)
	}
	backend.SetService(service)
	if err := backend.Connect(ctx, guildID); err != nil {
		t.Fatalf("local synthetic Lavalink handshake failed: %v", err)
	}
	if !backend.Available() {
		t.Fatal("connected synthetic Lavalink node was not reported available")
	}
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("synthetic Lavalink did not send its ready event")
	}

	first, err := backend.Search(ctx, "first")
	if err != nil || first.Title != "first" || first.Encoded != "opaque-first" || first.Duration != time.Minute {
		t.Fatalf("first loaded track=%+v err=%v", first, err)
	}
	second, err := backend.Search(ctx, "second")
	if err != nil || second.Title != "second" {
		t.Fatalf("second loaded track=%+v err=%v", second, err)
	}
	spotify, err := backend.Search(ctx, "spotify: tea party")
	if err != nil || spotify.Title != "tea party" || spotify.Encoded != "opaque-tea party" {
		t.Fatalf("Spotify search did not use the synthetic Spotify source: track=%+v err=%v", spotify, err)
	}
	linked, err := backend.Search(ctx, "https://open.spotify.com/track/0eG08cBeKk0mzykKjw4hcQ")
	if err != nil || linked.Title != "linked-track" {
		t.Fatalf("Spotify track URL was not resolved by the Lavalink adapter: track=%+v err=%v", linked, err)
	}
	playlist, truncated, err := backend.SearchTracks(ctx, "https://open.spotify.com/playlist/example")
	if err != nil || truncated || len(playlist) != 3 || playlist[0].Title != "playlist-one" ||
		playlist[1].Title != "playlist-two" || playlist[2].Title != "playlist-three" {
		t.Fatalf("Spotify playlist URL was not resolved in order: tracks=%+v truncated=%v err=%v", playlist, truncated, err)
	}
	boundedPlaylist, truncated, err := backend.SearchTracks(ctx, "https://open.spotify.com/playlist/large")
	if err != nil || !truncated || len(boundedPlaylist) != MaxQueueTracks {
		t.Fatalf("oversized Spotify playlist was not bounded: count=%d truncated=%v err=%v", len(boundedPlaylist), truncated, err)
	}
	if boundedPlaylist[MaxQueueTracks-1].Title != "large-49" {
		t.Fatalf("oversized Spotify playlist order ended with %+v", boundedPlaylist[MaxQueueTracks-1])
	}
	if _, _, err := backend.SearchTracks(ctx, "https://open.spotify.com/playlist/oversized"); err == nil {
		t.Fatal("Lavalink response exceeding the configured byte limit was accepted")
	}
	for _, query := range []string{
		"http://open.spotify.com/track/example",
		"https://127.0.0.1/latest/meta-data",
		"https://open.spotify.com.attacker.invalid/track/example",
		"https://user@open.spotify.com/track/example",
		"https://open.spotify.com:443/track/example",
	} {
		if _, _, err := backend.SearchTracks(ctx, query); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("unsupported direct URL %q returned error %v, want ErrInvalidRequest", query, err)
		}
	}
	mu.Lock()
	gotLoadRequests := append([]string(nil), loadRequests...)
	mu.Unlock()
	if len(gotLoadRequests) != 7 || gotLoadRequests[2] != "spsearch:tea party" ||
		gotLoadRequests[3] != "https://open.spotify.com/track/0eG08cBeKk0mzykKjw4hcQ" ||
		gotLoadRequests[4] != "https://open.spotify.com/playlist/example" ||
		gotLoadRequests[5] != "https://open.spotify.com/playlist/large" ||
		gotLoadRequests[6] != "https://open.spotify.com/playlist/oversized" {
		t.Fatalf("Lavalink load identifiers=%q; explicit Spotify searches and direct links must stay distinguishable", gotLoadRequests)
	}
	first.RequestedBy, second.RequestedBy = guildID, guildID
	first, start, err := service.queues.Enqueue(guildID, first)
	if err != nil || !start {
		t.Fatalf("first queue insertion start=%v err=%v", start, err)
	}
	second, start, err = service.queues.Enqueue(guildID, second)
	if err != nil || start {
		t.Fatalf("second queue insertion start=%v err=%v", start, err)
	}
	if err := backend.Start(ctx, guildID, first); err != nil {
		t.Fatalf("first local player update failed: %v", err)
	}
	awaitPlayerUpdates(t, updateSignals, 1)

	channelID := snowflake.ID(223456789012345678)
	backend.handleEvent(ctx, lavalinkEvent{kind: eventVoiceState, guildID: 123456789012345678,
		channelID: &channelID, sessionID: "synthetic-discord-voice-session"})
	backend.handleEvent(ctx, lavalinkEvent{kind: eventVoiceServer, guildID: 123456789012345678,
		token: "synthetic-voice-token", endpoint: "voice.example.invalid"})
	awaitPlayerUpdates(t, updateSignals, 1)
	mu.Lock()
	voicePatch := append([]byte(nil), playerBodies[1]...)
	mu.Unlock()
	var voiceUpdate struct {
		Voice struct {
			Token     string `json:"token"`
			Endpoint  string `json:"endpoint"`
			SessionID string `json:"sessionId"`
			ChannelID string `json:"channelId"`
		} `json:"voice"`
	}
	if err := json.Unmarshal(voicePatch, &voiceUpdate); err != nil ||
		voiceUpdate.Voice.Token != "synthetic-voice-token" ||
		voiceUpdate.Voice.Endpoint != "voice.example.invalid" ||
		voiceUpdate.Voice.SessionID != "synthetic-discord-voice-session" ||
		voiceUpdate.Voice.ChannelID != "223456789012345678" {
		t.Fatalf("voice handshake payload=%s err=%v", voicePatch, err)
	}

	mu.Lock()
	conn := voiceConn
	mu.Unlock()
	if conn == nil {
		t.Fatal("synthetic websocket connection was not captured")
	}
	trackEnd := map[string]any{"op": "event", "type": "TrackEndEvent", "guildId": guildID, "reason": "finished",
		"track": map[string]any{"encoded": first.Encoded, "userData": map[string]string{"playback_id": first.PlaybackID}}}
	if err := conn.WriteJSON(trackEnd); err != nil {
		t.Fatalf("unable to send synthetic track-end event: %v", err)
	}
	awaitPlayerUpdates(t, updateSignals, 1)
	state, err := service.queues.Snapshot(guildID)
	if err != nil || state.Current == nil || state.Current.Title != second.Title || state.Current.PlaybackID == second.PlaybackID {
		t.Fatalf("queue did not advance after protocol event: state=%+v err=%v", state, err)
	}
	mu.Lock()
	updates := playerUpdates
	mu.Unlock()
	if updates != 3 {
		t.Fatalf("player updates=%d, want track start, voice handshake, and one advancement", updates)
	}
	backend.Close()
	if backend.Available() {
		t.Fatal("closed Lavalink backend was reported available")
	}
}

func TestDisGoLinkRejectsLavalinkWithoutDAVE(t *testing.T) {
	const botID = "123456789012345678"
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSyntheticLavalinkInfo(w, r, "synthetic-password", 4, 1, 2, "") {
			return
		}
		if r.URL.Path != "/v4/websocket" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if err := conn.WriteJSON(map[string]any{"op": "ready", "sessionId": "synthetic-session"}); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		t.Fatal("DiscordGo test session initialization failed")
	}
	backend, err := NewDisGoLinkBackend(strings.TrimPrefix(server.URL, "http://"), "synthetic-password", false, session)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = backend.Connect(ctx, botID)
	if !errors.Is(err, ErrLavalinkDAVEUnsupported) {
		t.Fatalf("Connect error=%v, want explicit unsupported-DAVE error", err)
	}
	if backend.Available() {
		t.Fatal("DAVE-incompatible Lavalink node was reported available")
	}
}

func TestDisGoLinkReconnectOffersThePreviousSessionID(t *testing.T) {
	const (
		guildID   = "123456789012345678"
		sessionID = "synthetic-resumable-session"
	)
	var mu sync.Mutex
	attempt := 0
	resumeHeaders := make(chan string, 2)
	firstConnection := make(chan *websocket.Conn, 1)
	secondReady := make(chan struct{})
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSyntheticLavalinkInfo(w, r, "synthetic-password", 4, 2, 2, "") {
			return
		}
		if r.URL.Path != "/v4/websocket" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		mu.Lock()
		attempt++
		currentAttempt := attempt
		mu.Unlock()
		resumeHeaders <- r.Header.Get("Session-Id")
		if err := conn.WriteJSON(map[string]any{"op": "ready", "resumed": currentAttempt > 1, "sessionId": sessionID}); err != nil {
			_ = conn.Close()
			return
		}
		if currentAttempt == 1 {
			firstConnection <- conn
		} else {
			close(secondReady)
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		cancel()
		t.Fatal("DiscordGo test session initialization failed")
	}
	backend, err := NewDisGoLinkBackend(strings.TrimPrefix(server.URL, "http://"), "synthetic-password", false, session)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		cancel()
		backend.Close()
	}()
	if err := backend.Connect(ctx, guildID); err != nil {
		t.Fatalf("initial synthetic Lavalink connection failed: %v", err)
	}
	if initialHeader := <-resumeHeaders; initialHeader != "" {
		t.Fatalf("initial connection unexpectedly offered a session ID %q", initialHeader)
	}
	if !backend.Available() {
		t.Fatal("initial synthetic Lavalink session was not available")
	}
	conn := <-firstConnection
	if err := conn.Close(); err != nil {
		t.Fatalf("close first synthetic Lavalink connection: %v", err)
	}
	select {
	case header := <-resumeHeaders:
		if header != sessionID {
			t.Fatalf("reconnect offered session ID %q, want prior ID", header)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DisGoLink did not attempt a bounded-backoff reconnect")
	}
	select {
	case <-secondReady:
	case <-time.After(2 * time.Second):
		t.Fatal("synthetic Lavalink server did not accept the resumed session")
	}
	deadline := time.Now().Add(time.Second)
	for !backend.Available() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !backend.Available() {
		t.Fatal("reconnected synthetic Lavalink node was not reported available")
	}
}

func TestDisGoLinkCloseCancelsPendingReconnect(t *testing.T) {
	const botID = "123456789012345678"
	var mu sync.Mutex
	attempts := 0
	firstConnection := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveSyntheticLavalinkInfo(w, r, "synthetic-password", 4, 2, 2, "") {
			return
		}
		if r.URL.Path != "/v4/websocket" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		mu.Lock()
		attempts++
		currentAttempt := attempts
		mu.Unlock()
		_ = conn.WriteJSON(map[string]any{"op": "ready", "sessionId": "synthetic-session"})
		if currentAttempt == 1 {
			firstConnection <- conn
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		_ = conn.Close()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		cancel()
		t.Fatal("DiscordGo test session initialization failed")
	}
	backend, err := NewDisGoLinkBackend(strings.TrimPrefix(server.URL, "http://"), "synthetic-password", false, session)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := backend.Connect(ctx, botID); err != nil {
		cancel()
		t.Fatalf("initial synthetic Lavalink connection failed: %v", err)
	}
	conn := <-firstConnection
	if err := conn.Close(); err != nil {
		cancel()
		backend.Close()
		t.Fatalf("close first synthetic Lavalink connection: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for backend.Available() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	backend.Close()
	cancel()

	// An already-started websocket dial may cross the close boundary once. The
	// lifecycle must close that late session and prevent the retry loop from
	// continuing through another backoff interval.
	time.Sleep(3200 * time.Millisecond)
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts > 2 {
		t.Fatalf("Lavalink connection attempts after intentional close=%d, want at most one in-flight retry", gotAttempts)
	}
}

func TestSupportedTrackURLAllowlist(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "https://www.youtube.com/watch?v=example", want: true},
		{value: "https://youtu.be/example", want: true},
		{value: "https://music.youtube.com/watch?v=example", want: true},
		{value: "https://open.spotify.com/intl-de/track/example", want: true},
		{value: "http://youtube.com/watch?v=example"},
		{value: "https://youtube.com.attacker.invalid/watch?v=example"},
		{value: "https://open.spotify.com.attacker.invalid/track/example"},
		{value: "https://open.spotify.com:443/track/example"},
		{value: "https://open.spotify.com/"},
		{value: "https://192.0.2.1/track/example"},
	} {
		parsed, err := url.ParseRequestURI(test.value)
		got := err == nil && supportedTrackURL(parsed)
		if got != test.want {
			t.Errorf("supportedTrackURL(%q)=%v, want %v (parse error: %v)", test.value, got, test.want, err)
		}
	}
}

func TestSpotifySearchPrefixIsCaseInsensitiveAndRequiresTerms(t *testing.T) {
	for _, test := range []struct {
		query string
		want  string
		ok    bool
	}{
		{query: "spotify:artist title", want: "artist title", ok: true},
		{query: "SPOTIFY: artist title ", want: "artist title", ok: true},
		{query: "spotify:", ok: true},
		{query: "ordinary song", ok: false},
	} {
		got, ok := prefixedSpotifySearch(test.query)
		if got != test.want || ok != test.ok {
			t.Errorf("prefixedSpotifySearch(%q)=(%q,%v), want (%q,%v)", test.query, got, ok, test.want, test.ok)
		}
	}
}

func TestDiscordVoiceEventsForwardOnlyTheConfiguredBotIdentity(t *testing.T) {
	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		t.Fatal("DiscordGo test session initialization failed")
	}
	backend, err := NewDisGoLinkBackend("127.0.0.1:2333", "synthetic-password", false, session)
	if err != nil {
		t.Fatal(err)
	}
	backend.botID = "111111111111111111"
	backend.ctx = context.Background()
	backend.onVoiceStateUpdate(session, &discordgo.VoiceStateUpdate{VoiceState: &discordgo.VoiceState{
		GuildID: "222222222222222222", UserID: "333333333333333333", ChannelID: "444444444444444444", SessionID: "member-session",
	}})
	if len(backend.events) != 0 {
		t.Fatal("another member's voice-state update was forwarded")
	}
	backend.onVoiceStateUpdate(session, &discordgo.VoiceStateUpdate{VoiceState: &discordgo.VoiceState{
		GuildID: "222222222222222222", UserID: backend.botID, ChannelID: "444444444444444444", SessionID: "bot-session",
	}})
	select {
	case event := <-backend.events:
		if event.kind != eventVoiceState || event.guildID.String() != "222222222222222222" ||
			event.channelID == nil || event.channelID.String() != "444444444444444444" || event.sessionID != "bot-session" {
			t.Fatalf("forwarded bot voice-state event=%+v", event)
		}
	default:
		t.Fatal("the bot's voice-state update was not forwarded")
	}
}

func awaitPlayerUpdates(t *testing.T, updates <-chan struct{}, count int) {
	t.Helper()
	for range count {
		select {
		case <-updates:
		case <-time.After(3 * time.Second):
			t.Fatal(fmt.Sprintf("timed out waiting for %d synthetic player updates", count))
		}
	}
}

func serveSyntheticLavalinkInfo(w http.ResponseWriter, r *http.Request, password string,
	major, minor, patch int, preRelease string) bool {
	if r.URL.Path != "/v4/info" {
		return false
	}
	if r.Header.Get("Authorization") != password {
		http.Error(w, "unexpected synthetic Lavalink credentials", http.StatusUnauthorized)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"version": map[string]any{
		"semver": fmt.Sprintf("%d.%d.%d", major, minor, patch), "major": major, "minor": minor,
		"patch": patch, "preRelease": preRelease,
	}})
	return true
}
