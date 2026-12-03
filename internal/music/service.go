package music

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
)

var (
	errMusicUnavailable = errors.New("music backend is unavailable")
)

// Backend is the bounded network boundary used by Service. Implementations
// must honor context cancellation and must not log credential-bearing errors.
type Backend interface {
	Search(context.Context, string) (Track, error)
	BotVoiceChannel(string) string
	Join(context.Context, string, string) error
	Start(context.Context, string, Track) error
	Pause(context.Context, string, bool) error
	SetVolume(context.Context, string, uint8) error
	Seek(context.Context, string, time.Duration) error
	StopTrack(context.Context, string) error
	Leave(context.Context, string) error
}

// BatchSearchBackend optionally returns a bounded set of tracks from a
// playlist. Backends that do not implement it remain single-track compatible.
type BatchSearchBackend interface {
	SearchTracks(context.Context, string) ([]Track, bool, error)
}

// Service coordinates guild queues with a playback backend. All backend
// operations for one guild are serialized; different guilds remain independent.
type Service struct {
	backend Backend
	queues  *Manager
	mu      sync.Mutex
	locks   map[string]*guildLock
}

type guildLock struct {
	mu   sync.Mutex
	refs int
}

// NewService creates a music service around a bounded queue and backend.
func NewService(backend Backend) (*Service, error) {
	if backend == nil {
		return nil, ErrInvalidRequest
	}
	return &Service{backend: backend, queues: NewManager(), locks: make(map[string]*guildLock)}, nil
}

// PresenceSnapshot returns current unpaused tracks without holding queue locks
// across any Discord presence update.
func (s *Service) PresenceSnapshot() []PresenceTrack {
	if s == nil || s.queues == nil {
		return nil
	}
	return s.queues.PresenceSnapshot()
}

// ExecuteMusic implements the shared command executor contract.
func (s *Service) ExecuteMusic(ctx context.Context, invocation commands.Invocation, action string, args []string) (string, error) {
	if s == nil || s.backend == nil || ctx == nil || !guildIDPattern.MatchString(invocation.GuildID) ||
		!guildIDPattern.MatchString(invocation.UserID) {
		return "The Royal Orchestra is unavailable right now.", nil
	}
	unlock, ok := s.lockGuild(invocation.GuildID)
	if !ok {
		return "This server has reached the music activity limit.", nil
	}
	defer unlock()

	switch action {
	case "play":
		if len(args) != 1 || invocation.VoiceChannelID == "" {
			return "Join a voice channel and provide a track title, spotify: search, or supported URL first.", nil
		}
		currentChannel := s.backend.BotVoiceChannel(invocation.GuildID)
		if currentChannel != "" && currentChannel != invocation.VoiceChannelID {
			return "Join me in the voice channel where the orchestra is already playing.", nil
		}
		tracks := []Track(nil)
		truncated := false
		var err error
		if batchBackend, ok := s.backend.(BatchSearchBackend); ok {
			tracks, truncated, err = batchBackend.SearchTracks(ctx, args[0])
		} else {
			var track Track
			track, err = s.backend.Search(ctx, args[0])
			tracks = []Track{track}
		}
		if err != nil {
			return "I couldn't find that track right now.", nil
		}
		if len(tracks) == 0 || len(tracks) > MaxQueueTracks {
			return "That playlist is empty or exceeds the supported track limit.", nil
		}
		for i := range tracks {
			tracks[i].RequestedBy = invocation.UserID
		}
		queued, startNow, err := s.queues.EnqueueMany(invocation.GuildID, tracks)
		if err != nil {
			switch {
			case errors.Is(err, ErrQueueFull):
				return "This server's music queue is full. Please wait for a track to finish.", nil
			case errors.Is(err, ErrGuildLimit):
				return "The music service is at capacity right now.", nil
			default:
				return "That track could not be added to the queue.", nil
			}
		}
		if !startNow {
			if len(queued) == 1 {
				return fmt.Sprintf("Added **%s** to this server's queue.", queued[0].Title), nil
			}
			message := fmt.Sprintf("Added %d tracks from that playlist to this server's queue.", len(queued))
			if truncated {
				message = fmt.Sprintf("Added the first %d tracks from that playlist; the rest exceed this server's queue limit.", len(queued))
			}
			return message, nil
		}
		if currentChannel == "" {
			if err := s.backend.Join(ctx, invocation.GuildID, invocation.VoiceChannelID); err != nil {
				_ = s.queues.Stop(invocation.GuildID)
				return "I couldn't join that voice channel. Check my voice permissions and try again.", nil
			}
		}
		if err := s.backend.Start(ctx, invocation.GuildID, queued[0]); err != nil {
			return s.advanceAfterStartFailure(ctx, invocation.GuildID, queued[0].PlaybackID), nil
		}
		if len(queued) == 1 {
			return fmt.Sprintf("Our next dance is ready: **%s**.", queued[0].Title), nil
		}
		message := fmt.Sprintf("The first track is playing; %d more playlist tracks are queued.", len(queued)-1)
		if truncated {
			message = fmt.Sprintf("The first track is playing; %d more are queued. The playlist was capped at %d tracks.", len(queued)-1, len(queued))
		}
		return message, nil

	case "queue", "nowplaying":
		state, err := s.queues.Snapshot(invocation.GuildID)
		if err != nil {
			return "There is no music playing in this server yet.", nil
		}
		if action == "nowplaying" {
			return fmt.Sprintf("Now playing: **%s**.", state.Current.Title), nil
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Now: **%s** · repeat: **%s**", state.Current.Title, state.Repeat)
		for i, track := range state.Upcoming {
			if i >= 10 {
				fmt.Fprintf(&out, "\n…and %d more track(s).", len(state.Upcoming)-i)
				break
			}
			fmt.Fprintf(&out, "\n%d. %s", i+1, track.Title)
		}
		return out.String(), nil

	case "pause", "resume", "volume", "seek", "skip", "stop", "leave", "shuffle", "repeat", "remove", "move", "clear":
		if !s.sameVoiceChannel(invocation) {
			return "Join the same voice channel as the orchestra to control playback.", nil
		}
		state, err := s.queues.Snapshot(invocation.GuildID)
		if err != nil {
			return "There is no music playing in this server yet.", nil
		}
		switch action {
		case "pause", "resume":
			paused := action == "pause"
			if err := s.backend.Pause(ctx, invocation.GuildID, paused); err != nil {
				return "The orchestra couldn't change playback right now.", nil
			}
			if err := s.queues.SetPaused(invocation.GuildID, paused); err != nil {
				return "The player state needs a moment to recover.", nil
			}
			if paused {
				return "The music is paused for a little breath.", nil
			}
			return "The orchestra is playing again.", nil
		case "volume":
			if len(args) != 1 {
				return "Choose a volume from 0 to 100.", nil
			}
			var volume uint8
			if _, err := fmt.Sscan(args[0], &volume); err != nil || volume > 100 || fmt.Sprint(volume) != args[0] {
				return "Choose a volume from 0 to 100.", nil
			}
			if err := s.backend.SetVolume(ctx, invocation.GuildID, volume); err != nil {
				return "The orchestra couldn't adjust its volume right now.", nil
			}
			if err := s.queues.SetVolume(invocation.GuildID, volume); err != nil {
				return "The player state needs a moment to recover.", nil
			}
			return fmt.Sprintf("Playback volume is now %d%%.", volume), nil
		case "seek":
			if len(args) != 1 {
				return "Give me a position such as 90, 1:30, or 1:02:30.", nil
			}
			position, valid := parseSeekPosition(args[0], state.Current.Duration)
			if !valid {
				return "That position is outside the current track.", nil
			}
			if err := s.backend.Seek(ctx, invocation.GuildID, position); err != nil {
				return "The orchestra couldn't seek to that position right now.", nil
			}
			return fmt.Sprintf("We have moved to %s in the current track.", position.Round(time.Second)), nil
		case "shuffle":
			if len(args) != 0 {
				return "Shuffle does not take extra arguments.", nil
			}
			count, err := s.queues.ShuffleUpcoming(invocation.GuildID)
			if err != nil {
				return "I couldn't shuffle this server's queue right now.", nil
			}
			return fmt.Sprintf("The next %d queued track(s) have been shuffled.", count), nil
		case "repeat":
			if len(args) != 1 || (RepeatMode(args[0]) != RepeatOff && RepeatMode(args[0]) != RepeatAll && RepeatMode(args[0]) != RepeatOne) {
				return "Choose repeat mode: off, all, or one.", nil
			}
			mode := RepeatMode(args[0])
			if err := s.queues.SetRepeat(invocation.GuildID, mode); err != nil {
				return "I couldn't update repeat mode right now.", nil
			}
			return fmt.Sprintf("Repeat mode is now **%s**.", mode), nil
		case "remove":
			if len(args) != 1 {
				return "Choose a queued position to remove.", nil
			}
			position, err := strconv.Atoi(args[0])
			if err != nil || position < 1 {
				return "Queue positions start at 1; the current track cannot be removed this way.", nil
			}
			removed, err := s.queues.RemoveUpcoming(invocation.GuildID, position-1)
			if err != nil {
				return "That queued position is not available.", nil
			}
			return fmt.Sprintf("Removed **%s** from this server's queue.", removed.Title), nil
		case "move":
			if len(args) != 2 {
				return "Give the queued track's current and new positions.", nil
			}
			from, fromErr := strconv.Atoi(args[0])
			to, toErr := strconv.Atoi(args[1])
			if fromErr != nil || toErr != nil || from < 1 || to < 1 || s.queues.MoveUpcoming(invocation.GuildID, from-1, to-1) != nil {
				return "Those queue positions are not available.", nil
			}
			return fmt.Sprintf("Moved queued track %d to position %d.", from, to), nil
		case "clear":
			if len(args) != 0 {
				return "Clear queue does not take extra arguments.", nil
			}
			if err := s.queues.ClearUpcoming(invocation.GuildID); err != nil {
				return "I couldn't clear this server's queue right now.", nil
			}
			return "The current track will finish; the rest of this server's queue is clear.", nil
		case "skip":
			if err := s.backend.StopTrack(ctx, invocation.GuildID); err != nil {
				return "I couldn't skip this track right now.", nil
			}
			next, advanced, err := s.queues.Skip(invocation.GuildID, state.Current.PlaybackID)
			if err != nil || !advanced {
				return "The current track has ended.", nil
			}
			if err := s.backend.Start(ctx, invocation.GuildID, next); err != nil {
				return s.advanceAfterStartFailure(ctx, invocation.GuildID, next.PlaybackID), nil
			}
			return fmt.Sprintf("On to our next musical adventure: **%s**.", next.Title), nil
		case "stop":
			if err := s.backend.StopTrack(ctx, invocation.GuildID); err != nil {
				return "I couldn't stop playback right now.", nil
			}
			_ = s.queues.Stop(invocation.GuildID)
			return "Playback has stopped and this server's queue is clear.", nil
		case "leave":
			if err := s.backend.Leave(ctx, invocation.GuildID); err != nil {
				return "I couldn't leave the voice channel just yet.", nil
			}
			_ = s.queues.Stop(invocation.GuildID)
			return "The Royal Orchestra has left the voice channel.", nil
		}
	case "__complete":
		return "", nil
	}
	return "I don't recognize that music action.", nil
}

func parseSeekPosition(value string, trackDuration time.Duration) (time.Duration, bool) {
	if value == "" || len(value) > 16 || trackDuration <= 0 {
		return 0, false
	}
	var position time.Duration
	if strings.Contains(value, ":") {
		parts := strings.Split(value, ":")
		if len(parts) != 2 && len(parts) != 3 {
			return 0, false
		}
		values := make([]int64, len(parts))
		for i, part := range parts {
			parsed, err := strconv.ParseInt(part, 10, 32)
			if err != nil || parsed < 0 || (i > 0 && parsed >= 60) {
				return 0, false
			}
			if (len(parts) == 2 && i == 0 && parsed > 1440) || (len(parts) == 3 && i == 0 && parsed > 24) {
				return 0, false
			}
			values[i] = parsed
		}
		seconds := values[len(values)-1] + 60*values[len(values)-2]
		if len(values) == 3 {
			seconds += 3600 * values[0]
		}
		position = time.Duration(seconds) * time.Second
	} else {
		seconds, err := strconv.ParseInt(value, 10, 32)
		if err != nil || seconds < 0 {
			return 0, false
		}
		position = time.Duration(seconds) * time.Second
	}
	return position, position < trackDuration
}

// TrackEnded advances a guild queue after a matching Lavalink track-end event.
func (s *Service) TrackEnded(ctx context.Context, guildID, playbackID string) error {
	if s == nil || ctx == nil {
		return ErrInvalidRequest
	}
	unlock, ok := s.lockGuild(guildID)
	if !ok {
		return ErrGuildLimit
	}
	defer unlock()
	next, advanced, err := s.queues.Complete(guildID, playbackID)
	if err != nil || !advanced {
		return err
	}
	if err := s.backend.Start(ctx, guildID, next); err != nil {
		_ = s.advanceAfterStartFailure(ctx, guildID, next.PlaybackID)
		return errMusicUnavailable
	}
	return nil
}

// PlayerDisconnected clears volatile queue state after the Discord voice
// connection or Lavalink player is lost. Queue state is intentionally
// process-local and must not survive a disconnected player as if it were live.
func (s *Service) PlayerDisconnected(ctx context.Context, guildID string) {
	if s == nil || ctx == nil || ctx.Err() != nil {
		return
	}
	unlock, ok := s.lockGuild(guildID)
	if !ok {
		return
	}
	defer unlock()
	_ = s.queues.Stop(guildID)
}

func (s *Service) advanceAfterStartFailure(ctx context.Context, guildID, failedID string) string {
	for attempts := 0; attempts < MaxQueueTracks; attempts++ {
		next, advanced, err := s.queues.Complete(guildID, failedID)
		if err != nil || !advanced {
			return "The track couldn't start, so playback has stopped safely."
		}
		if err := s.backend.Start(ctx, guildID, next); err == nil {
			return fmt.Sprintf("A track was unavailable; now playing **%s** instead.", next.Title)
		}
		failedID = next.PlaybackID
	}
	_ = s.queues.Stop(guildID)
	return "Several tracks were unavailable, so this server's queue has been cleared."
}

func (s *Service) sameVoiceChannel(invocation commands.Invocation) bool {
	return invocation.VoiceChannelID != "" && s.backend.BotVoiceChannel(invocation.GuildID) == invocation.VoiceChannelID
}

func (s *Service) lockGuild(guildID string) (func(), bool) {
	if !guildIDPattern.MatchString(guildID) {
		return nil, false
	}
	s.mu.Lock()
	entry := s.locks[guildID]
	if entry == nil {
		if len(s.locks) >= MaxActiveGuilds {
			s.mu.Unlock()
			return nil, false
		}
		entry = &guildLock{}
		s.locks[guildID] = entry
	}
	entry.refs++
	s.mu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.mu.Lock()
		entry.refs--
		if entry.refs == 0 && s.locks[guildID] == entry {
			delete(s.locks, guildID)
		}
		s.mu.Unlock()
	}, true
}
