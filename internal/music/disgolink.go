package music

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/bwmarrin/discordgo"
	"github.com/disgoorg/disgolink/v4/disgolink"
	"github.com/disgoorg/disgolink/v4/lavalink"
	"github.com/disgoorg/snowflake/v2"
)

const (
	lavalinkNodeName             = "nekotori"
	lavalinkConnectTimeout       = 20 * time.Second
	lavalinkEventBuffer          = MaxActiveGuilds * 2
	maxLavalinkLoadResponseBytes = 1 << 20
	minimumLavalinkMajor         = 4
	minimumLavalinkMinor         = 2
)

var errLavalinkUnavailable = errors.New("Lavalink is unavailable")

// ErrLavalinkDAVEUnsupported reports a reachable node below the supported
// DAVE-capable Lavalink version. Retrying the same node cannot fix this error.
var ErrLavalinkDAVEUnsupported = errors.New("Lavalink node does not meet the required DAVE version")

type lavalinkEvent struct {
	kind       uint8
	guildID    snowflake.ID
	channelID  *snowflake.ID
	sessionID  string
	token      string
	endpoint   string
	playbackID string
}

const (
	eventVoiceState uint8 = iota + 1
	eventVoiceServer
	eventTrackEnd
	eventPlayerDisconnect
)

// DisGoLinkBackend adapts DiscordGo voice events and DisGoLink's Lavalink v4
// client to the music service boundary. Connect performs network I/O only when
// explicitly called after the Discord Gateway is ready.
type DisGoLinkBackend struct {
	address  string
	password string
	secure   bool
	session  *discordgo.Session

	mu             sync.RWMutex
	botID          string
	client         *disgolink.Client
	service        *Service
	ready          atomic.Bool
	events         chan lavalinkEvent
	ctx            context.Context
	cancel         context.CancelFunc
	started        bool
	removeHandlers []func()
}

// NewDisGoLinkBackend creates an unconnected adapter for one bot identity.
func NewDisGoLinkBackend(address, password string, secure bool, session *discordgo.Session) (*DisGoLinkBackend, error) {
	if address == "" || password == "" || session == nil {
		return nil, ErrInvalidRequest
	}
	return &DisGoLinkBackend{address: address, password: password, secure: secure, session: session,
		events: make(chan lavalinkEvent, lavalinkEventBuffer)}, nil
}

// SetService attaches the queue coordinator used for matching Lavalink events.
func (b *DisGoLinkBackend) SetService(service *Service) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.service = service
	b.mu.Unlock()
}

// Connect authenticates one DisGoLink session as the supplied Discord bot ID.
// The caller should provide a startup context with a finite deadline.
func (b *DisGoLinkBackend) Connect(ctx context.Context, botID string) error {
	if b == nil || ctx == nil || ctx.Err() != nil || b.session == nil {
		return ErrInvalidRequest
	}
	userID, err := strconv.ParseUint(botID, 10, 64)
	if err != nil || userID == 0 {
		return ErrInvalidRequest
	}
	b.mu.Lock()
	if b.ready.Load() && b.client != nil && b.client.BestNode() != nil {
		b.mu.Unlock()
		return nil
	}
	if b.started && (b.ctx == nil || b.ctx.Err() != nil) {
		b.mu.Unlock()
		return errLavalinkUnavailable
	}
	if !b.started {
		b.ctx, b.cancel = context.WithCancel(ctx)
		b.started = true
		go b.runEvents(b.ctx)
		b.removeHandlers = append(b.removeHandlers,
			b.session.AddHandler(b.onVoiceStateUpdate),
			b.session.AddHandler(b.onVoiceServerUpdate))
	}
	lifecycleCtx := b.ctx
	if lifecycleCtx == nil || lifecycleCtx.Err() != nil {
		b.mu.Unlock()
		return errLavalinkUnavailable
	}
	readyCh := make(chan struct{})
	var readyOnce sync.Once
	b.ready.Store(false)
	client := disgolink.New(snowflake.ID(userID),
		disgolink.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		disgolink.WithListenerFunc(func(event *disgolink.ReadyEvent) {
			if event == nil {
				return
			}
			if lifecycleCtx.Err() != nil {
				// A reconnect may already be inside its websocket dial when the
				// backend is closed. Shut that late session down immediately; the
				// DisGoLink node then marks itself closed and cannot retry again.
				if node := event.Node(); node != nil {
					node.Close()
				}
				return
			}
			b.ready.Store(true)
			readyOnce.Do(func() { close(readyCh) })
		}),
		disgolink.WithListenerFunc(func(event *disgolink.PlayerTrackEndEvent) {
			if event == nil || !event.Reason.MayStartNext() {
				return
			}
			playbackID := playbackIDFromUserData([]byte(event.Track.UserData))
			if playbackID == "" {
				return
			}
			b.enqueue(lifecycleCtx, lavalinkEvent{kind: eventTrackEnd, guildID: event.GuildID, playbackID: playbackID})
		}),
		disgolink.WithListenerFunc(func(event *disgolink.PlayerTrackExceptionEvent) {
			if event == nil {
				return
			}
			if playbackID := playbackIDFromUserData([]byte(event.Track.UserData)); playbackID != "" {
				b.enqueue(lifecycleCtx, lavalinkEvent{kind: eventTrackEnd, guildID: event.GuildID, playbackID: playbackID})
			}
		}),
		disgolink.WithListenerFunc(func(event *disgolink.PlayerTrackStuckEvent) {
			if event == nil {
				return
			}
			if playbackID := playbackIDFromUserData([]byte(event.Track.UserData)); playbackID != "" {
				b.enqueue(lifecycleCtx, lavalinkEvent{kind: eventTrackEnd, guildID: event.GuildID, playbackID: playbackID})
			}
		}),
		disgolink.WithListenerFunc(func(event *disgolink.PlayerWebSocketClosedEvent) {
			if event != nil {
				b.enqueue(lifecycleCtx, lavalinkEvent{kind: eventPlayerDisconnect, guildID: event.GuildID})
			}
		}))
	b.client = client
	b.botID = botID
	b.mu.Unlock()
	connectCtx, cancel := context.WithTimeout(ctx, lavalinkConnectTimeout)
	defer cancel()
	node, err := client.AddNode(connectCtx, disgolink.NodeConfig{Name: lavalinkNodeName, Address: b.address,
		Password: b.password, Secure: b.secure})
	if err == nil {
		select {
		case <-readyCh:
		case <-connectCtx.Done():
			err = connectCtx.Err()
		}
	}
	if err == nil {
		var info *lavalink.Info
		if node == nil || node.Rest == nil {
			err = errLavalinkUnavailable
		} else {
			info, err = node.Rest.Info(connectCtx)
		}
		if err == nil && (info == nil || !supportsDAVE(info.Version)) {
			err = ErrLavalinkDAVEUnsupported
		}
	}
	if err != nil {
		client.Close()
		b.ready.Store(false)
		b.mu.Lock()
		if b.client == client {
			b.client = nil
		}
		b.mu.Unlock()
		if errors.Is(err, ErrLavalinkDAVEUnsupported) {
			return ErrLavalinkDAVEUnsupported
		}
		return errLavalinkUnavailable
	}
	return nil
}

func supportsDAVE(version lavalink.Version) bool {
	return version.Major == minimumLavalinkMajor && version.Minor >= minimumLavalinkMinor && version.PreRelease == ""
}

// Close removes Gateway handlers and closes the Lavalink client.
func (b *DisGoLinkBackend) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	client := b.client
	b.client = nil
	b.ready.Store(false)
	cancel := b.cancel
	b.cancel = nil
	removers := append([]func(){}, b.removeHandlers...)
	b.removeHandlers = nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, remove := range removers {
		if remove != nil {
			remove()
		}
	}
	if client != nil {
		client.Close()
	}
}

func (b *DisGoLinkBackend) Search(ctx context.Context, query string) (Track, error) {
	tracks, _, err := b.SearchTracks(ctx, query)
	if err != nil {
		return Track{}, err
	}
	if len(tracks) == 0 {
		return Track{}, errLavalinkUnavailable
	}
	return tracks[0], nil
}

// SearchTracks resolves one track or a bounded playlist from Lavalink. Search
// results intentionally keep the existing first-match behavior.
func (b *DisGoLinkBackend) SearchTracks(ctx context.Context, query string) ([]Track, bool, error) {
	query = strings.TrimSpace(query)
	if ctx == nil || query == "" || len([]rune(query)) > 256 {
		return nil, false, ErrInvalidRequest
	}
	client := b.currentClient()
	if client == nil {
		return nil, false, errLavalinkUnavailable
	}
	node := client.BestNode()
	if node == nil {
		return nil, false, errLavalinkUnavailable
	}
	identifier := query
	if sourceQuery, ok := prefixedSpotifySearch(query); ok {
		if sourceQuery == "" {
			return nil, false, ErrInvalidRequest
		}
		identifier = "spsearch:" + sourceQuery
	} else if strings.HasPrefix(strings.ToLower(query), "http://") || strings.HasPrefix(strings.ToLower(query), "https://") {
		parsed, err := url.ParseRequestURI(query)
		if err != nil || !supportedTrackURL(parsed) {
			return nil, false, ErrInvalidRequest
		}
		identifier = query
	} else {
		identifier = lavalink.SearchTypeYouTube.Apply(query)
	}
	result, err := loadTracksBounded(ctx, node, identifier)
	if err != nil || result == nil {
		return nil, false, errLavalinkUnavailable
	}
	selected := make([]lavalink.Track, 0, 1)
	truncated := false
	switch data := result.Data.(type) {
	case lavalink.Track:
		selected = append(selected, data)
	case lavalink.Search:
		if len(data) == 0 {
			return nil, false, errLavalinkUnavailable
		}
		selected = append(selected, data[0])
	case lavalink.Playlist:
		if len(data.Tracks) == 0 {
			return nil, false, errLavalinkUnavailable
		}
		selected = data.Tracks
		if len(selected) > MaxQueueTracks {
			selected = selected[:MaxQueueTracks]
			truncated = true
		}
	default:
		return nil, false, errLavalinkUnavailable
	}
	tracks := make([]Track, len(selected))
	for i, loaded := range selected {
		lengthMillis := loaded.Info.Length.Milliseconds()
		if lengthMillis < 0 || lengthMillis > int64((24*time.Hour)/time.Millisecond) {
			return nil, false, errLavalinkUnavailable
		}
		uri := ""
		if loaded.Info.URI != nil {
			uri = *loaded.Info.URI
		}
		track := Track{Encoded: loaded.Encoded, Title: loaded.Info.Title, Artist: loaded.Info.Author, URI: uri,
			Duration: time.Duration(lengthMillis) * time.Millisecond}
		if !validTrack(Track{Encoded: track.Encoded, Title: track.Title, URI: track.URI,
			Duration: track.Duration, RequestedBy: "123456789012345678"}) {
			return nil, false, errLavalinkUnavailable
		}
		tracks[i] = track
	}
	return tracks, truncated, nil
}

func supportedTrackURL(parsed *url.URL) bool {
	if parsed == nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.User != nil ||
		parsed.Opaque != "" || parsed.Port() != "" || parsed.Path == "" || parsed.Path == "/" {
		return false
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtu.be", "open.spotify.com":
		return true
	default:
		return false
	}
}

func loadTracksBounded(ctx context.Context, node *disgolink.Node, identifier string) (*lavalink.LoadResult, error) {
	if ctx == nil || node == nil || node.Rest == nil || identifier == "" {
		return nil, ErrInvalidRequest
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"/v4/loadtracks?identifier="+url.QueryEscape(identifier), nil)
	if err != nil {
		return nil, err
	}
	response, err := node.Rest.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, errLavalinkUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxLavalinkLoadResponseBytes+1))
	if err != nil || len(body) > maxLavalinkLoadResponseBytes {
		return nil, errLavalinkUnavailable
	}
	var result lavalink.LoadResult
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, errLavalinkUnavailable
	}
	return &result, nil
}

// prefixedSpotifySearch recognizes the explicit user-facing Spotify search
// syntax while leaving direct URLs and ordinary YouTube searches unchanged.
func prefixedSpotifySearch(query string) (string, bool) {
	const prefix = "spotify:"
	if len(query) < len(prefix) || !strings.EqualFold(query[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(query[len(prefix):]), true
}

func (b *DisGoLinkBackend) BotVoiceChannel(guildID string) string {
	if b == nil || b.session == nil || b.session.State == nil {
		return ""
	}
	b.mu.RLock()
	botID := b.botID
	b.mu.RUnlock()
	state, err := b.session.State.VoiceState(guildID, botID)
	if err != nil || state == nil {
		return ""
	}
	return state.ChannelID
}

func (b *DisGoLinkBackend) Join(ctx context.Context, guildID, channelID string) error {
	if ctx == nil || ctx.Err() != nil || b.BotVoiceChannel(guildID) != "" || channelID == "" {
		return ErrInvalidRequest
	}
	if b.currentClient() == nil {
		return errLavalinkUnavailable
	}
	return b.session.ChannelVoiceJoinManual(guildID, channelID, false, false)
}

func (b *DisGoLinkBackend) Start(ctx context.Context, guildID string, track Track) error {
	client, node, id, err := b.player(ctx, guildID)
	if err != nil || track.PlaybackID == "" {
		return errLavalinkUnavailable
	}
	encoded := lavalink.Track{Encoded: track.Encoded}
	encoded, err = encoded.WithUserData(map[string]string{"playback_id": track.PlaybackID})
	if err != nil {
		return errLavalinkUnavailable
	}
	player := client.PlayerOnNode(node, id)
	if player == nil {
		return errLavalinkUnavailable
	}
	if err := player.Update(ctx, disgolink.WithTrack(encoded)); err != nil {
		return errLavalinkUnavailable
	}
	return nil
}

func (b *DisGoLinkBackend) Pause(ctx context.Context, guildID string, paused bool) error {
	client, node, id, err := b.player(ctx, guildID)
	if err != nil {
		return errLavalinkUnavailable
	}
	if err := client.PlayerOnNode(node, id).Update(ctx, disgolink.WithPaused(paused)); err != nil {
		return errLavalinkUnavailable
	}
	return nil
}

func (b *DisGoLinkBackend) SetVolume(ctx context.Context, guildID string, volume uint8) error {
	if volume > 100 {
		return ErrInvalidRequest
	}
	client, node, id, err := b.player(ctx, guildID)
	if err != nil {
		return errLavalinkUnavailable
	}
	if err := client.PlayerOnNode(node, id).Update(ctx, disgolink.WithVolume(int(volume)*10)); err != nil {
		return errLavalinkUnavailable
	}
	return nil
}

func (b *DisGoLinkBackend) Seek(ctx context.Context, guildID string, position time.Duration) error {
	if position < 0 || position > 24*time.Hour {
		return ErrInvalidRequest
	}
	client, node, id, err := b.player(ctx, guildID)
	if err != nil {
		return errLavalinkUnavailable
	}
	if err := client.PlayerOnNode(node, id).Update(ctx, disgolink.WithPosition(lavalink.Duration(position.Milliseconds()))); err != nil {
		return errLavalinkUnavailable
	}
	return nil
}

func (b *DisGoLinkBackend) StopTrack(ctx context.Context, guildID string) error {
	client, node, id, err := b.player(ctx, guildID)
	if err != nil {
		return errLavalinkUnavailable
	}
	if err := client.PlayerOnNode(node, id).Update(ctx, disgolink.WithNullTrack()); err != nil {
		return errLavalinkUnavailable
	}
	return nil
}

func (b *DisGoLinkBackend) Leave(ctx context.Context, guildID string) error {
	if err := b.StopTrack(ctx, guildID); err != nil {
		return err
	}
	return b.session.ChannelVoiceJoinManual(guildID, "", true, true)
}

func (b *DisGoLinkBackend) player(ctx context.Context, guildID string) (*disgolink.Client, *disgolink.Node, snowflake.ID, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, nil, 0, ErrInvalidRequest
	}
	id, err := strconv.ParseUint(guildID, 10, 64)
	if err != nil || id == 0 {
		return nil, nil, 0, ErrInvalidRequest
	}
	client := b.currentClient()
	if client == nil {
		return nil, nil, 0, errLavalinkUnavailable
	}
	node := client.BestNode()
	if node == nil {
		return nil, nil, 0, errLavalinkUnavailable
	}
	return client, node, snowflake.ID(id), nil
}

func (b *DisGoLinkBackend) currentClient() *disgolink.Client {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	client := b.client
	b.mu.RUnlock()
	if !b.ready.Load() {
		return nil
	}
	return client
}

// Available reports whether the configured Lavalink node is currently
// connected. It exposes no endpoint, session, or authentication details.
func (b *DisGoLinkBackend) Available() bool {
	client := b.currentClient()
	if client == nil {
		return false
	}
	node := client.BestNode()
	return node != nil && node.Status() == disgolink.StatusConnected
}

func (b *DisGoLinkBackend) onVoiceStateUpdate(_ *discordgo.Session, event *discordgo.VoiceStateUpdate) {
	if event == nil || event.VoiceState == nil {
		return
	}
	b.mu.RLock()
	botID := b.botID
	b.mu.RUnlock()
	if event.UserID != botID || event.GuildID == "" {
		return
	}
	guildID, err := strconv.ParseUint(event.GuildID, 10, 64)
	if err != nil || guildID == 0 {
		return
	}
	var channelID *snowflake.ID
	if event.ChannelID != "" {
		value, parseErr := strconv.ParseUint(event.ChannelID, 10, 64)
		if parseErr != nil || value == 0 {
			return
		}
		parsed := snowflake.ID(value)
		channelID = &parsed
	}
	b.enqueue(b.runContext(), lavalinkEvent{kind: eventVoiceState, guildID: snowflake.ID(guildID), channelID: channelID, sessionID: event.SessionID})
}

func (b *DisGoLinkBackend) onVoiceServerUpdate(_ *discordgo.Session, event *discordgo.VoiceServerUpdate) {
	if event == nil || event.GuildID == "" || event.Endpoint == "" || event.Token == "" || b.BotVoiceChannel(event.GuildID) == "" {
		return
	}
	guildID, err := strconv.ParseUint(event.GuildID, 10, 64)
	if err != nil || guildID == 0 {
		return
	}
	b.enqueue(b.runContext(), lavalinkEvent{kind: eventVoiceServer, guildID: snowflake.ID(guildID), token: event.Token, endpoint: event.Endpoint})
}

func (b *DisGoLinkBackend) runContext() context.Context {
	b.mu.RLock()
	ctx := b.ctx
	b.mu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (b *DisGoLinkBackend) enqueue(ctx context.Context, event lavalinkEvent) {
	if ctx == nil {
		return
	}
	select {
	case <-ctx.Done():
	case b.events <- event:
	}
}

func (b *DisGoLinkBackend) runEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-b.events:
			b.handleEvent(ctx, event)
		}
	}
}

func (b *DisGoLinkBackend) handleEvent(ctx context.Context, event lavalinkEvent) {
	if event.kind == eventPlayerDisconnect || (event.kind == eventVoiceState && event.channelID == nil) {
		b.disconnectQueue(ctx, event.guildID)
	}
	client := b.currentClient()
	if client == nil || client.BestNode() == nil {
		return
	}
	switch event.kind {
	case eventVoiceState:
		if event.channelID == nil && client.ExistingPlayer(event.guildID) == nil {
			return
		}
		client.OnVoiceStateUpdate(ctx, event.guildID, event.channelID, event.sessionID)
	case eventVoiceServer:
		client.OnVoiceServerUpdate(ctx, event.guildID, event.token, event.endpoint)
	case eventTrackEnd:
		b.mu.RLock()
		service := b.service
		b.mu.RUnlock()
		if service != nil {
			reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			if err := service.TrackEnded(reqCtx, strconv.FormatUint(uint64(event.guildID), 10), event.playbackID); err != nil {
				return
			}
		}
	case eventPlayerDisconnect:
		return
	}
}

func (b *DisGoLinkBackend) disconnectQueue(ctx context.Context, guildID snowflake.ID) {
	b.mu.RLock()
	service := b.service
	b.mu.RUnlock()
	if service != nil {
		service.PlayerDisconnected(ctx, strconv.FormatUint(uint64(guildID), 10))
	}
}

func playbackIDFromUserData(data json.RawMessage) string {
	var userData struct {
		PlaybackID string `json:"playback_id"`
	}
	if len(data) == 0 || json.Unmarshal(data, &userData) != nil || len(userData.PlaybackID) > 64 {
		return ""
	}
	return userData.PlaybackID
}

var _ Backend = (*DisGoLinkBackend)(nil)
var _ commands.MusicExecutor = (*Service)(nil)
