package commands

import (
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	afkStatusTTL = 24 * time.Hour
	afkMaxUsers  = 4096
	afkMaxReason = 120
)

var afkReasonControl = regexp.MustCompile(`[\x00-\x1f\x7f]+`)

// AFKStatus is a short-lived, guild-scoped away notice.
type AFKStatus struct {
	Reason string
	Since  time.Time
}

// AFKManager keeps bounded transient status; it intentionally does not write
// these temporary notices into the economy database.
type AFKManager struct {
	mu       sync.Mutex
	statuses map[string]AFKStatus
	now      func() time.Time
}

func NewAFKManager() *AFKManager {
	return &AFKManager{statuses: make(map[string]AFKStatus), now: time.Now}
}

func (m *AFKManager) Set(guildID, userID, reason string) bool {
	if m == nil || m.now == nil || m.statuses == nil || !discordUserIDPattern.MatchString(guildID) ||
		!discordUserIDPattern.MatchString(userID) {
		return false
	}
	reason = afkReasonControl.ReplaceAllString(strings.TrimSpace(reason), " ")
	reason = strings.ReplaceAll(reason, "@", "@\u200b")
	if reason == "" {
		reason = "Away for a little while."
	}
	if utf8.RuneCountInString(reason) > afkMaxReason {
		return false
	}
	key := guildID + "\x00" + userID
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	m.expire(now)
	if _, exists := m.statuses[key]; !exists && len(m.statuses) >= afkMaxUsers {
		return false
	}
	m.statuses[key] = AFKStatus{Reason: reason, Since: now}
	return true
}

func (m *AFKManager) Status(guildID, userID string) (AFKStatus, bool) {
	if m == nil || m.now == nil || m.statuses == nil || !discordUserIDPattern.MatchString(guildID) ||
		!discordUserIDPattern.MatchString(userID) {
		return AFKStatus{}, false
	}
	key := guildID + "\x00" + userID
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	m.expire(now)
	status, exists := m.statuses[key]
	return status, exists
}

func (m *AFKManager) Clear(guildID, userID string) (AFKStatus, bool) {
	if m == nil || m.now == nil || m.statuses == nil || !discordUserIDPattern.MatchString(guildID) ||
		!discordUserIDPattern.MatchString(userID) {
		return AFKStatus{}, false
	}
	key := guildID + "\x00" + userID
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	m.expire(now)
	status, exists := m.statuses[key]
	delete(m.statuses, key)
	return status, exists
}

func (m *AFKManager) expire(now time.Time) {
	for key, status := range m.statuses {
		if now.Sub(status.Since) >= afkStatusTTL {
			delete(m.statuses, key)
		}
	}
}

func (r *Registry) AFKStatus(guildID, userID string) (AFKStatus, bool) {
	if r == nil || r.afk == nil {
		return AFKStatus{}, false
	}
	return r.afk.Status(guildID, userID)
}

func (r *Registry) ClearAFKStatus(guildID, userID string) (AFKStatus, bool) {
	if r == nil || r.afk == nil {
		return AFKStatus{}, false
	}
	return r.afk.Clear(guildID, userID)
}
