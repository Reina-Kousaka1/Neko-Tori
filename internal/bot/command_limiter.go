package bot

import "sync"

type commandLimiter struct {
	mu       sync.Mutex
	active   int
	byGuild  map[string]int
	maxTotal int
	maxGuild int
	closed   bool
	idle     chan struct{}
}

func newCommandLimiter() *commandLimiter {
	idle := make(chan struct{})
	close(idle)
	return &commandLimiter{byGuild: make(map[string]int), maxTotal: maxConcurrentCommands,
		maxGuild: maxConcurrentCommandsGuild, idle: idle}
}

func (l *commandLimiter) acquire(guildID string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.active >= l.maxTotal || l.byGuild[guildID] >= l.maxGuild {
		return false
	}
	if l.active == 0 {
		l.idle = make(chan struct{})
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
	if l.active == 0 {
		close(l.idle)
	}
}

func (l *commandLimiter) stop() <-chan struct{} {
	if l == nil {
		idle := make(chan struct{})
		close(idle)
		return idle
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	return l.idle
}
