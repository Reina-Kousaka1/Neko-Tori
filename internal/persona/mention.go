// Package persona provides bounded, deterministic Neko-Tori response pools.
package persona

import (
	"crypto/sha256"
	"time"
)

var mentionResponses = [...][]string{
	{"I was just passing by the Neko Boutique. Did you need me? ♡", "A little bell rang, and here I am. What can I do for you?", "You called? I was only pretending not to notice, nya~"},
	{"The afternoon is looking lovely. What shall we do? ✧", "I am here, paws at the ready. What do you need?", "A little company makes any quiet moment nicer, don't you think? ♡"},
	{"Still awake? I can keep you company for a little while. 🐾", "The night is calm, and I am listening. What is on your mind?", "I heard my name in the moonlight. How can I help? ✧"},
}

// MentionResponse selects a stable response for a message ID without storing
// user data or relying on process-global random state.
func MentionResponse(messageID string, now time.Time) string {
	pool := 0
	hour := now.Hour()
	if hour < 5 || hour >= 18 {
		pool = 2
	} else if hour >= 12 {
		pool = 1
	}
	digest := sha256.Sum256([]byte(messageID))
	index := int(digest[0]) % len(mentionResponses[pool])
	return mentionResponses[pool][index]
}
