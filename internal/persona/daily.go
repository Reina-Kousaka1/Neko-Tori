package persona

import (
	"crypto/sha256"
	"fmt"
)

var dailySuccessResponses = [...]string{
	"Look at you, showing up again. I added **%d Neko Coins**; your balance is **%d Neko Coins** and your streak is **%s**. Don't get smug. 🖤",
	"Fine, your timing is almost respectable. **%d Neko Coins** are yours; that makes **%d Neko Coins** total and a **%s streak**. Enjoy the rare approval. 🖤",
	"A daily claim, right on cue: **%d Neko Coins** added, **%d Neko Coins** in your balance, and **%s** on your streak. I suppose you can be consistent when you try. ✧",
}

// DailyReward selects a stable, playful response using the durable request ID.
// Replaying an interaction therefore keeps the same wording and reported values.
func DailyReward(requestID string, reward, balance int64, streak uint64) string {
	digest := sha256.Sum256([]byte(requestID))
	template := dailySuccessResponses[int(digest[0])%len(dailySuccessResponses)]
	return fmt.Sprintf(template, reward, balance, dayCount(streak))
}

func dayCount(days uint64) string {
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("%d %s", days, unit)
}
