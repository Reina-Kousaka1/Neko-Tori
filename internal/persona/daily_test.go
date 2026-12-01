package persona

import (
	"strings"
	"testing"
)

func TestDailyRewardUsesToriVoiceAndActualValues(t *testing.T) {
	first := DailyReward("interaction-1", 125, 475, 4)
	if first != DailyReward("interaction-1", 125, 475, 4) {
		t.Fatal("same durable interaction should select the same response")
	}
	for _, value := range []string{"125 Neko Coins", "475 Neko Coins"} {
		if !strings.Contains(first, value) {
			t.Errorf("daily response %q omits required value %q", first, value)
		}
	}
	if !strings.Contains(first, "4 days") {
		t.Errorf("daily response %q omits the streak", first)
	}
	if !strings.Contains(first, "🖤") && !strings.Contains(first, "✧") {
		t.Errorf("daily response %q does not use Tori's established tone", first)
	}
	if strings.Contains(first, "Royal Ribbon") {
		t.Fatalf("Tori's daily response uses Justine's currency: %q", first)
	}
	if response := DailyReward("single-day", 25, 50, 1); !strings.Contains(response, "1 day") || strings.Contains(response, "1 days") {
		t.Fatalf("singular streak was formatted incorrectly: %q", response)
	}
}

func TestRenderDailyRewardTemplateRequiresSafeCompleteNekoCoinCopy(t *testing.T) {
	template := "Look at you. {reward} Neko Coins added; {balance} Neko Coins total, with a {streak} streak. 🖤"
	want := "Look at you. 125 Neko Coins added; 475 Neko Coins total, with a 1 day streak. 🖤"
	got, err := RenderDailyRewardTemplate(template, 125, 475, 1, "en-US")
	if err != nil || got != want {
		t.Fatalf("rendered daily response=%q err=%v, want %q", got, err, want)
	}
	for _, invalid := range []string{
		"{reward} Neko Coins, {balance} Neko Coins.",
		"{reward} Royal Ribbons, {balance} Royal Ribbons, {streak}.",
		"{reward} Neko Coins, {balance} Neko Coins, {streak}, <@123>.",
		"{reward} Neko Coins, {balance} Neko Coins, {streak}, @everyone.",
		"{reward} Neko Coins, {balance} Neko Coins, {streak}, {unknown}.",
	} {
		if rendered, err := RenderDailyRewardTemplate(invalid, 1, 2, 3, "en"); err == nil {
			t.Errorf("invalid daily template rendered as %q", rendered)
		}
	}

	german, err := RenderDailyRewardTemplate("Na bitte: {reward} Neko Coins dazu, {balance} Neko Coins insgesamt und deine Serie liegt bei {streak}. 🖤",
		25, 50, 1, "de-CH")
	if err != nil || german != "Na bitte: 25 Neko Coins dazu, 50 Neko Coins insgesamt und deine Serie liegt bei 1 Tag. 🖤" {
		t.Fatalf("localized daily response=%q err=%v", german, err)
	}
}
