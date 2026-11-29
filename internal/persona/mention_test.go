package persona

import (
	"testing"
	"time"
)

func TestMentionResponseIsStableAndTimeContextual(t *testing.T) {
	morning := MentionResponse("message-1", time.Date(2026, time.January, 1, 9, 0, 0, 0, time.UTC))
	repeated := MentionResponse("message-1", time.Date(2026, time.January, 1, 9, 0, 0, 0, time.UTC))
	if morning == "" || morning != repeated {
		t.Fatalf("response=%q repeated=%q", morning, repeated)
	}
	day := MentionResponse("message-1", time.Date(2026, time.January, 1, 14, 0, 0, 0, time.UTC))
	evening := MentionResponse("message-1", time.Date(2026, time.January, 1, 21, 0, 0, 0, time.UTC))
	if day == "" || evening == "" || day == evening {
		t.Fatalf("expected contextual response pools, got day=%q evening=%q", day, evening)
	}
}
