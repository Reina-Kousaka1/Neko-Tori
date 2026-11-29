package music

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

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
	StopTrack(context.Context, string) error
	Leave(context.Context, string) error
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
			return "Join a voice channel and provide one track title or supported URL first.", nil
		}
		currentChannel := s.backend.BotVoiceChannel(invocation.GuildID)
		if currentChannel != "" && currentChannel != invocation.VoiceChannelID {
			return "Join me in the voice channel where the orchestra is already playing.", nil
		}
		track, err := s.backend.Search(ctx, args[0])
		if err != nil {
			return "I couldn't find that track right now.", nil
		}
		track.RequestedBy = invocation.UserID
		queued, startNow, err := s.queues.Enqueue(invocation.GuildID, track)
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
			return fmt.Sprintf("Added **%s** to this server's queue.", queued.Title), nil
		}
		if currentChannel == "" {
			if err := s.backend.Join(ctx, invocation.GuildID, invocation.VoiceChannelID); err != nil {
				_, _, _ = s.queues.Complete(invocation.GuildID, queued.PlaybackID)
				return "I couldn't join that voice channel. Check my voice permissions and try again.", nil
			}
		}
		if err := s.backend.Start(ctx, invocation.GuildID, queued); err != nil {
			return s.advanceAfterStartFailure(ctx, invocation.GuildID, queued.PlaybackID), nil
		}
		return fmt.Sprintf("Our next dance is ready: **%s**.", queued.Title), nil

	case "queue", "nowplaying":
		state, err := s.queues.Snapshot(invocation.GuildID)
		if err != nil {
			return "There is no music playing in this server yet.", nil
		}
		if action == "nowplaying" {
			return fmt.Sprintf("Now playing: **%s**.", state.Current.Title), nil
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Now: **%s**", state.Current.Title)
		for i, track := range state.Upcoming {
			if i >= 10 {
				fmt.Fprintf(&out, "\n…and %d more track(s).", len(state.Upcoming)-i)
				break
			}
			fmt.Fprintf(&out, "\n%d. %s", i+1, track.Title)
		}
		return out.String(), nil

	case "pause", "resume", "volume", "skip", "stop", "leave":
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
