// Package music owns bounded, guild-isolated playback queue state.
package music

import (
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"regexp"
	"sort"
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
	Artist      string
	URI         string
	Duration    time.Duration
	RequestedBy string
}

type Snapshot struct {
	Current  *Track
	Upcoming []Track
	Paused   bool
	Volume   uint8
	Repeat   RepeatMode
}

// PresenceTrack is a copy of one currently playing guild track. The guild ID
// remains a string so snowflakes are never rounded through a numeric type.
type PresenceTrack struct {
	GuildID string
	Title   string
	Artist  string
}

// RepeatMode controls how a completed current track affects this guild queue.
type RepeatMode string

const (
	RepeatOff RepeatMode = "off"
	RepeatAll RepeatMode = "all"
	RepeatOne RepeatMode = "one"
)

type guildQueue struct {
	current  *Track
	upcoming []Track
	paused   bool
	volume   uint8
	repeat   RepeatMode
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
	tracks, startNow, err := m.EnqueueMany(guildID, []Track{track})
	if err != nil {
		return Track{}, false, err
	}
	return tracks[0], startNow, nil
}

// EnqueueMany appends a bounded group atomically. It either queues every
// validated track in order or leaves the guild queue unchanged.
func (m *Manager) EnqueueMany(guildID string, tracks []Track) ([]Track, bool, error) {
	if m == nil || !guildIDPattern.MatchString(guildID) || len(tracks) == 0 || len(tracks) > MaxQueueTracks {
		return nil, false, ErrInvalidRequest
	}
	prepared := make([]Track, len(tracks))
	for i, track := range tracks {
		if !validTrack(track) {
			return nil, false, ErrInvalidRequest
		}
		track.Title = strings.ReplaceAll(track.Title, "@", "@\u200b")
		if len([]rune(track.Title)) > 256 {
			return nil, false, ErrInvalidRequest
		}
		prepared[i] = track
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil {
		if len(m.guilds) >= MaxActiveGuilds {
			return nil, false, ErrGuildLimit
		}
		queue = &guildQueue{volume: 100, repeat: RepeatOff}
	}
	if queueSize(queue)+len(prepared) > MaxQueueTracks {
		return nil, false, ErrQueueFull
	}
	if ^uint64(0)-m.nextID < uint64(len(prepared)) {
		return nil, false, ErrInvalidRequest
	}
	for i := range prepared {
		m.nextID++
		prepared[i].PlaybackID = fmt.Sprintf("play-%d", m.nextID)
	}
	startNow := queue.current == nil
	if startNow {
		current := prepared[0]
		queue.current = &current
		queue.upcoming = append(queue.upcoming, prepared[1:]...)
	} else {
		queue.upcoming = append(queue.upcoming, prepared...)
	}
	m.guilds[guildID] = queue
	return append([]Track(nil), prepared...), startNow, nil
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
	if queue.repeat == RepeatOne || (queue.repeat == RepeatAll && len(queue.upcoming) == 0) {
		if m.nextID == ^uint64(0) {
			return Track{}, false, ErrInvalidRequest
		}
		m.nextID++
		queue.current.PlaybackID = fmt.Sprintf("play-%d", m.nextID)
		return *queue.current, true, nil
	}
	if len(queue.upcoming) > 0 && m.nextID == ^uint64(0) {
		return Track{}, false, ErrInvalidRequest
	}
	if len(queue.upcoming) == 0 {
		delete(m.guilds, guildID)
		return Track{}, false, nil
	}
	if queue.repeat == RepeatAll {
		queue.upcoming = append(queue.upcoming, *queue.current)
	}
	next := queue.upcoming[0]
	queue.upcoming[0] = Track{}
	queue.upcoming = queue.upcoming[1:]
	m.nextID++
	next.PlaybackID = fmt.Sprintf("play-%d", m.nextID)
	queue.current = &next
	return next, true, nil
}

// ClearUpcoming removes queued tracks while leaving the current playback intact.
func (m *Manager) ClearUpcoming(guildID string) error {
	if m == nil || !guildIDPattern.MatchString(guildID) {
		return ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return ErrNoPlayer
	}
	for i := range queue.upcoming {
		queue.upcoming[i] = Track{}
	}
	queue.upcoming = nil
	return nil
}

// RemoveUpcoming removes the zero-based queued position, excluding the current track.
func (m *Manager) RemoveUpcoming(guildID string, index int) (Track, error) {
	if m == nil || !guildIDPattern.MatchString(guildID) || index < 0 {
		return Track{}, ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return Track{}, ErrNoPlayer
	}
	if index >= len(queue.upcoming) {
		return Track{}, ErrInvalidRequest
	}
	removed := queue.upcoming[index]
	copy(queue.upcoming[index:], queue.upcoming[index+1:])
	queue.upcoming[len(queue.upcoming)-1] = Track{}
	queue.upcoming = queue.upcoming[:len(queue.upcoming)-1]
	return removed, nil
}

// MoveUpcoming changes the zero-based order of two queued positions.
func (m *Manager) MoveUpcoming(guildID string, from, to int) error {
	if m == nil || !guildIDPattern.MatchString(guildID) || from < 0 || to < 0 {
		return ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return ErrNoPlayer
	}
	if from >= len(queue.upcoming) || to >= len(queue.upcoming) {
		return ErrInvalidRequest
	}
	track := queue.upcoming[from]
	if from < to {
		copy(queue.upcoming[from:to], queue.upcoming[from+1:to+1])
	} else if from > to {
		copy(queue.upcoming[to+1:from+1], queue.upcoming[to:from])
	}
	queue.upcoming[to] = track
	return nil
}

// ShuffleUpcoming randomizes only queued tracks, never the current playback.
func (m *Manager) ShuffleUpcoming(guildID string) (int, error) {
	if m == nil || !guildIDPattern.MatchString(guildID) {
		return 0, ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return 0, ErrNoPlayer
	}
	rand.Shuffle(len(queue.upcoming), func(i, j int) {
		queue.upcoming[i], queue.upcoming[j] = queue.upcoming[j], queue.upcoming[i]
	})
	return len(queue.upcoming), nil
}

// SetRepeat changes the guild queue repeat mode.
func (m *Manager) SetRepeat(guildID string, mode RepeatMode) error {
	if m == nil || !guildIDPattern.MatchString(guildID) || (mode != RepeatOff && mode != RepeatAll && mode != RepeatOne) {
		return ErrInvalidRequest
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	queue := m.guilds[guildID]
	if queue == nil || queue.current == nil {
		return ErrNoPlayer
	}
	queue.repeat = mode
	return nil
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
	return Snapshot{Current: &current, Upcoming: append([]Track(nil), queue.upcoming...), Paused: queue.paused,
		Volume: queue.volume, Repeat: queue.repeat}, nil
}

// PresenceSnapshot returns a sorted, lock-consistent copy of unpaused tracks.
// Callers make Discord API calls only after this method has released the lock.
func (m *Manager) PresenceSnapshot() []PresenceTrack {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tracks := make([]PresenceTrack, 0, len(m.guilds))
	for guildID, queue := range m.guilds {
		if queue == nil || queue.paused || queue.current == nil || queue.current.Title == "" {
			continue
		}
		tracks = append(tracks, PresenceTrack{GuildID: guildID, Title: queue.current.Title, Artist: queue.current.Artist})
	}
	sort.Slice(tracks, func(i, j int) bool { return tracks[i].GuildID < tracks[j].GuildID })
	return tracks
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
