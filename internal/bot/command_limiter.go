package bot

import "sync"

type commandLimiter struct {
	mu       sync.Mutex
	active   int
	byGuild  map[string]int
	maxTotal int
	maxGuild int
}

func newCommandLimiter() *commandLimiter {
	return &commandLimiter{byGuild: make(map[string]int), maxTotal: maxConcurrentCommands, maxGuild: maxConcurrentCommandsGuild}
}

func (l *commandLimiter) acquire(guildID string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active >= l.maxTotal || l.byGuild[guildID] >= l.maxGuild {
		return false
	}
	l.active++
	l.byGuild[guildID]++
	return true
}

func (l *commandLimiter) release(guildID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	active := l.byGuild[guildID]
	if active == 0 {
		return
	}
	if active == 1 {
		delete(l.byGuild, guildID)
	} else {
		l.byGuild[guildID] = active - 1
	}
	l.active--
}
