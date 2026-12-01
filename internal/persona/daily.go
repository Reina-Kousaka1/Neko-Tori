package persona

import (
	"crypto/sha256"
	"fmt"
	"strings"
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

// RenderDailyRewardTemplate expands the three bounded placeholders accepted in
// operator-managed NekoDB daily response variants. It rejects unsafe or
// incomplete templates so configured copy cannot omit the committed values.
func RenderDailyRewardTemplate(template string, reward, balance int64, streak uint64, locale string) (string, error) {
	if len(template) == 0 || len(template) > 320 || strings.Contains(template, "<@") ||
		strings.Contains(strings.ToLower(template), "@everyone") || strings.Contains(strings.ToLower(template), "@here") ||
		!strings.Contains(strings.ToLower(template), "neko coins") || strings.Contains(strings.ToLower(template), "royal ribbon") {
		return "", fmt.Errorf("invalid daily response template")
	}
	for _, placeholder := range []string{"{reward}", "{balance}", "{streak}"} {
		if !strings.Contains(template, placeholder) {
			return "", fmt.Errorf("daily response template is missing a required value")
		}
	}
	response := strings.NewReplacer(
		"{reward}", fmt.Sprintf("%d", reward),
		"{balance}", fmt.Sprintf("%d", balance),
		"{streak}", dailyStreakText(streak, locale),
	).Replace(template)
	if strings.ContainsAny(response, "{}") || len(response) > 2000 {
		return "", fmt.Errorf("invalid daily response template")
	}
	return response, nil
}

func dailyStreakText(days uint64, locale string) string {
	if strings.EqualFold(locale, "de") || strings.HasPrefix(strings.ToLower(locale), "de-") {
		unit := "Tage"
		if days == 1 {
			unit = "Tag"
		}
		return fmt.Sprintf("%d %s", days, unit)
	}
	return dayCount(days)
}

func dayCount(days uint64) string {
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("%d %s", days, unit)
}
