package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/bwmarrin/discordgo"
)

type suggestionRoundTripper struct {
	calls atomic.Int32
	body  []byte
}

func (r *suggestionRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	r.body, _ = io.ReadAll(request.Body)
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"id":"message","channel_id":"suggestions"}`)), Request: request}, nil
}

func TestPublishSuggestionChecksDestinationAndCoalescesDuplicateRequest(t *testing.T) {
	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	state := discordgo.NewState()
	state.Ready.User = &discordgo.User{ID: "bot"}
	permissions := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
	if err := state.GuildAdd(&discordgo.Guild{ID: "guild", Roles: []*discordgo.Role{{ID: "guild", Permissions: permissions}},
		Members: []*discordgo.Member{{GuildID: "guild", User: &discordgo.User{ID: "bot"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := state.ChannelAdd(&discordgo.Channel{ID: "suggestions", GuildID: "guild", Type: discordgo.ChannelTypeGuildText}); err != nil {
		t.Fatal(err)
	}
	session.State = state
	roundTripper := &suggestionRoundTripper{}
	session.Client = &http.Client{Transport: roundTripper}
	bot := &Bot{session: session, config: config.Config{SuggestionChannelID: "suggestions"}, suggestionRequests: make(map[string]*suggestionRequest)}
	invocation := commands.Invocation{GuildID: "guild", UserID: "author", RequestID: "interaction"}
	var callers sync.WaitGroup
	for range 12 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			if err := bot.PublishSuggestion(context.Background(), invocation, "Please add a helpful feature @everyone"); err != nil {
				t.Errorf("publish/replay suggestion: %v", err)
			}
		}()
	}
	callers.Wait()
	if roundTripper.calls.Load() != 1 {
		t.Fatalf("Discord send count=%d, want one", roundTripper.calls.Load())
	}
	var payload struct {
		Embeds          []discordgo.MessageEmbed          `json:"embeds"`
		AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
	}
	if err := json.Unmarshal(roundTripper.body, &payload); err != nil {
		t.Fatalf("decode message payload: %v", err)
	}
	if len(payload.Embeds) != 1 || strings.Contains(payload.Embeds[0].Description, "@everyone") ||
		payload.AllowedMentions == nil || len(payload.AllowedMentions.Parse) != 0 {
		t.Fatalf("unsafe suggestion payload: %+v", payload)
	}
	if err := bot.PublishSuggestion(context.Background(), invocation, "A different idea for this request"); err == nil {
		t.Fatal("same request ID with another payload was accepted")
	}
	if err := bot.PublishSuggestion(context.Background(), commands.Invocation{GuildID: "guild", UserID: "author", RequestID: "next-interaction"}, "Another valid idea here"); err != commands.ErrSuggestionCooldown {
		t.Fatalf("rapid second suggestion error=%v, want cooldown", err)
	}
	if err := bot.PublishSuggestion(context.Background(), commands.Invocation{GuildID: "another-guild", UserID: "author", RequestID: "other"}, "Another valid idea here"); err == nil {
		t.Fatal("cross-guild destination was accepted")
	}
	if roundTripper.calls.Load() != 1 {
		t.Fatalf("rejected request reached Discord; send count=%d", roundTripper.calls.Load())
	}
}
