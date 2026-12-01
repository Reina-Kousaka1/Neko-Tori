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
