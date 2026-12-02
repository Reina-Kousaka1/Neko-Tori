package commands

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	outbreakReplayTTL  = 30 * time.Minute
	outbreakMaxReplays = 4096
)

type outbreakReplay struct {
	action   string
	response string
	updated  time.Time
}

// OutbreakManager resolves bounded, no-stakes one-shot scenarios. Its replay
// receipt is process-local because outcomes have no persistent consequences.
type OutbreakManager struct {
	mu      sync.Mutex
	replays map[string]outbreakReplay
	choose  func(int) (int, error)
	now     func() time.Time
}

func NewOutbreakManager() *OutbreakManager {
	return &OutbreakManager{replays: make(map[string]outbreakReplay), choose: secureChoice, now: time.Now}
}

func (m *OutbreakManager) Resolve(guildID, userID, requestID, action string) string {
	if m == nil || m.replays == nil || m.choose == nil || m.now == nil ||
		!discordUserIDPattern.MatchString(guildID) || !discordUserIDPattern.MatchString(userID) ||
		!discordUserIDPattern.MatchString(requestID) {
		return "I couldn't identify that outbreak request safely. Please try again."
	}
	action = strings.ToLower(strings.TrimSpace(action))
	threshold, label, ok := outbreakRule(action)
	if !ok {
		return "Choose shelter, supply-run, or rescue. This one-shot scenario has no Neko Coin stakes."
	}
	key := guildID + "\x00" + userID + "\x00" + requestID
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	for replayKey, replay := range m.replays {
		if now.Sub(replay.updated) >= outbreakReplayTTL {
			delete(m.replays, replayKey)
		}
	}
	if previous, exists := m.replays[key]; exists {
		if previous.action != action {
			return "That request ID was already used for a different outbreak choice."
		}
		return previous.response
	}
	if len(m.replays) >= outbreakMaxReplays {
		return "The outbreak scenario desk is briefly busy. Please try again shortly."
	}
	roll, err := m.choose(100)
	if err != nil || roll < 0 || roll >= 100 {
		return "I couldn't safely resolve that scenario just now. Please try again."
	}
	var response string
	if roll < threshold {
		response = fmt.Sprintf("You chose **%s** and made it through the outbreak. No Neko Coins were involved.", label)
	} else {
		response = fmt.Sprintf("Your **%s** plan didn't work this time. The scenario is over; no Neko Coins were involved.", label)
	}
	m.replays[key] = outbreakReplay{action: action, response: response, updated: now}
	return response
}

func outbreakRule(action string) (int, string, bool) {
	switch action {
	case "shelter":
		return 80, "shelter", true
	case "supply-run":
		return 55, "supply run", true
	case "rescue":
		return 60, "rescue", true
	default:
		return 0, "", false
	}
}
