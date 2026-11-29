// Package music owns bounded, guild-isolated playback queue state.
package music

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	MaxQueueTracks       = 50
	MaxActiveGuilds      = 256
	maxEncodedTrackBytes = 4 << 10
)

var (
	ErrInvalidRequest = errors.New("invalid music queue request")
	ErrQueueFull      = errors.New("music queue is full")
	ErrGuildLimit     = errors.New("active music queue limit reached")
	ErrNoPlayer       = errors.New("no active music queue")
)

var guildIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// Track contains display-safe metadata and the opaque Lavalink track string.
// PlaybackID is generated locally and must be attached to Lavalink userData so
// duplicate or stale TrackEnd events cannot advance the queue twice.
type Track struct {
	PlaybackID  string
	Encoded     string
	Title       string
	URI         string
	Duration    time.Duration
	RequestedBy string
}

type Snapshot struct {
	Current  *Track
	Upcoming []Track
	Paused   bool
	Volume   uint8
}

type guildQueue struct {
	current  *Track
	upcoming []Track
	paused   bool
	volume   uint8
}

// Manager keeps independent in-memory queues for each guild. It performs no
// network or Discord calls while holding its lock.
type Manager struct {
	mu     sync.Mutex
	guilds map[string]*guildQueue
	nextID uint64
}

func NewManager() *Manager { return &Manager{guilds: make(map[string]*guildQueue)} }

// Enqueue appends a resolved track and reports whether it should start now.
func (m *Manager) Enqueue(guildID string, track Track) (Track, bool, error) {
	if m == nil || !guildIDPattern.MatchString(guildID) || !validTrack(track) {
		return Track{}, false, ErrInvalidRequest
	}
	track.Title = strings.ReplaceAll(track.Title, "@", "@\u200b")
	if len([]rune(track.Title)) > 256 {
		return Track{}, false, ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil {
		if len(m.guilds) >= MaxActiveGuilds {
			return Track{}, false, ErrGuildLimit
		}
		if m.nextID == ^uint64(0) {
			return Track{}, false, ErrInvalidRequest
		}
		queue = &guildQueue{volume: 100}
		m.guilds[guildID] = queue
	}
	if queueSize(queue) >= MaxQueueTracks {
		return Track{}, false, ErrQueueFull
	}
	if m.nextID == ^uint64(0) {
		return Track{}, false, ErrInvalidRequest
	}
	m.nextID++
	track.PlaybackID = fmt.Sprintf("play-%d", m.nextID)
	if queue.current == nil {
		copy := track
		queue.current = &copy
		return track, true, nil
	}
	queue.upcoming = append(queue.upcoming, track)
	return track, false, nil
}

// Complete advances only when playbackID identifies the current playback.
// Repeated or late Lavalink events are ignored.
func (m *Manager) Complete(guildID, playbackID string) (Track, bool, error) {
	return m.advance(guildID, playbackID)
}

// Skip advances the queue and returns the next track, if any.
func (m *Manager) Skip(guildID, playbackID string) (Track, bool, error) {
	return m.advance(guildID, playbackID)
}

func (m *Manager) advance(guildID, playbackID string) (Track, bool, error) {
	if m == nil || !guildIDPattern.MatchString(guildID) || playbackID == "" {
		return Track{}, false, ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return Track{}, false, ErrNoPlayer
	}
	if queue.current.PlaybackID != playbackID {
		return Track{}, false, nil
	}
	queue.paused = false
	if len(queue.upcoming) == 0 {
		delete(m.guilds, guildID)
		return Track{}, false, nil
	}
	next := queue.upcoming[0]
	queue.upcoming[0] = Track{}
	queue.upcoming = queue.upcoming[1:]
	queue.current = &next
	return next, true, nil
}

// Stop clears one guild queue. It does not affect other guilds.
func (m *Manager) Stop(guildID string) error {
	if m == nil || !guildIDPattern.MatchString(guildID) {
		return ErrInvalidRequest
	}
	m.mu.Lock()
	delete(m.guilds, guildID)
	m.mu.Unlock()
	return nil
}

func (m *Manager) SetPaused(guildID string, paused bool) error {
	if m == nil || !guildIDPattern.MatchString(guildID) {
		return ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return ErrNoPlayer
	}
	queue.paused = paused
	return nil
}

func (m *Manager) SetVolume(guildID string, volume uint8) error {
	if m == nil || !guildIDPattern.MatchString(guildID) || volume > 100 {
		return ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if !guildIDPattern.MatchString(guildID) || queue == nil || queue.current == nil {
		return ErrNoPlayer
	}
	queue.volume = volume
	return nil
}

func (m *Manager) Snapshot(guildID string) (Snapshot, error) {
	if m == nil || !guildIDPattern.MatchString(guildID) {
		return Snapshot{}, ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return Snapshot{}, ErrNoPlayer
	}
	current := *queue.current
	return Snapshot{Current: &current, Upcoming: append([]Track(nil), queue.upcoming...), Paused: queue.paused, Volume: queue.volume}, nil
}

func queueSize(queue *guildQueue) int {
	size := len(queue.upcoming)
	if queue.current != nil {
		size++
	}
	return size
}

func validTrack(track Track) bool {
	if track.Encoded == "" || len(track.Encoded) > maxEncodedTrackBytes || strings.ContainsAny(track.Encoded, "\r\n") ||
		track.Title == "" || len([]rune(track.Title)) > 256 || strings.ContainsAny(track.Title, "\r\n") ||
		track.Duration < 0 || track.Duration > 24*time.Hour || !guildIDPattern.MatchString(track.RequestedBy) {
		return false
	}
	if track.URI != "" {
		parsed, err := url.ParseRequestURI(track.URI)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
			return false
		}
	}
	return true
}
