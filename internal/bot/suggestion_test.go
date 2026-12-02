package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/database"
	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	"github.com/bwmarrin/discordgo"
)

type suggestionRoundTripper struct {
	calls atomic.Int32
	body  []byte
	err   error
}

func (r *suggestionRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	r.body, _ = io.ReadAll(request.Body)
	if r.err != nil {
		return nil, r.err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"id":"234567890123456789","channel_id":"234567890123456780"}`)), Request: request}, nil
}

type memorySuggestionOutbox struct {
	mu    sync.Mutex
	items map[string]v1.SuggestionDeliveryItem
}

func newMemorySuggestionOutbox() *memorySuggestionOutbox {
	return &memorySuggestionOutbox{items: make(map[string]v1.SuggestionDeliveryItem)}
}

func suggestionKey(guildID, interactionID string) string { return guildID + ":" + interactionID }

func (s *memorySuggestionOutbox) EnqueueSuggestion(_ context.Context, message v1.SuggestionDeliveryMessage) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := suggestionKey(message.GuildID, message.RequestID)
	digest := suggestionTestDigest(message)
	if item, ok := s.items[key]; ok {
		if item.Digest != digest {
			return false, errors.New("conflict")
		}
		return true, nil
	}
	now := time.Now().UTC()
	message.CreatedAt = now
	s.items[key] = v1.SuggestionDeliveryItem{Message: message, State: "pending", Digest: digest, CreatedAt: now,
		ExpiresAt: now.Add(7 * 24 * time.Hour)}
	return false, nil
}

func suggestionTestDigest(message v1.SuggestionDeliveryMessage) string {
	encoded, _ := json.Marshal(struct {
		GuildID   string `json:"guild_id"`
		RequestID string `json:"request_id"`
		UserID    string `json:"user_id"`
		ChannelID string `json:"channel_id"`
		Content   string `json:"content"`
	}{message.GuildID, message.RequestID, message.UserID, message.ChannelID, message.Content})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (s *memorySuggestionOutbox) GetSuggestion(_ context.Context, guildID, userID, interactionID string) (v1.SuggestionDeliveryItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[suggestionKey(guildID, interactionID)]
	if ok && item.Message.UserID != userID {
		return v1.SuggestionDeliveryItem{}, false, errors.New("not found")
	}
	return item, ok, nil
}

func (s *memorySuggestionOutbox) ClaimSuggestion(_ context.Context, guildID, workerID string) (v1.SuggestionDeliveryItem, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.items))
	for key, item := range s.items {
		if item.Message.GuildID == guildID && item.State == "pending" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return v1.SuggestionDeliveryItem{}, false, nil
	}
	item := s.items[keys[0]]
	item.State = "claimed"
	item.ClaimID = workerID
	item.ClaimUntil = time.Now().Add(2 * time.Minute)
	s.items[keys[0]] = item
	return item, true, nil
}

func (s *memorySuggestionOutbox) ResolveSuggestion(_ context.Context, guildID, interactionID, workerID, action, discordMessageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := suggestionKey(guildID, interactionID)
	item, ok := s.items[key]
	if !ok || item.State != "claimed" || item.ClaimID != workerID {
		return errors.New("invalid claim")
	}
	item.ClaimID = ""
	item.ClaimUntil = time.Time{}
	switch action {
	case "delivered":
		item.State = "delivered"
		item.Message.Content = ""
		item.DiscordMessageID = discordMessageID
		item.DeliveredAt = time.Now().UTC()
	case "unknown":
		item.State = "unknown"
	case "release":
		item.State = "pending"
	default:
		return errors.New("invalid action")
	}
	s.items[key] = item
	return nil
}

func (s *memorySuggestionOutbox) MaintainSuggestions(context.Context, string, string, string, int) (int, error) {
	return 0, nil
}

func TestPublishSuggestionChecksDestinationAndCoalescesDuplicateRequest(t *testing.T) {
	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	state := discordgo.NewState()
	state.Ready.User = &discordgo.User{ID: "123456789012345670"}
	permissions := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
	if err := state.GuildAdd(&discordgo.Guild{ID: "123456789012345678", Roles: []*discordgo.Role{{ID: "123456789012345678", Permissions: permissions}},
		Members: []*discordgo.Member{{GuildID: "123456789012345678", User: &discordgo.User{ID: "123456789012345670"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := state.ChannelAdd(&discordgo.Channel{ID: "234567890123456780", GuildID: "123456789012345678", Type: discordgo.ChannelTypeGuildText}); err != nil {
		t.Fatal(err)
	}
	session.State = state
	roundTripper := &suggestionRoundTripper{}
	session.Client = &http.Client{Transport: roundTripper}
	bot := &Bot{session: session, registry: commands.NewRegistry(), config: config.Config{SuggestionChannelID: "234567890123456780"}, suggestionRequests: make(map[string]*suggestionRequest)}
	if err := bot.RegisterSuggestionOutbox(newMemorySuggestionOutbox()); err != nil {
		t.Fatal(err)
	}
	invocation := commands.Invocation{GuildID: "123456789012345678", UserID: "345678901234567890", RequestID: "456789012345678901"}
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
	if err := bot.PublishSuggestion(context.Background(), commands.Invocation{GuildID: "123456789012345678", UserID: "345678901234567890", RequestID: "567890123456789012"}, "Another valid idea here"); err != commands.ErrSuggestionCooldown {
		t.Fatalf("rapid second suggestion error=%v, want cooldown", err)
	}
	if err := bot.PublishSuggestion(context.Background(), commands.Invocation{GuildID: "456789012345678901", UserID: "345678901234567890", RequestID: "567890123456789012"}, "Another valid idea here"); err == nil {
		t.Fatal("cross-guild destination was accepted")
	}
	if roundTripper.calls.Load() != 1 {
		t.Fatalf("rejected request reached Discord; send count=%d", roundTripper.calls.Load())
	}
}

func TestSuggestionDeliveryReceiptSurvivesBotRecreation(t *testing.T) {
	store := newMemorySuggestionOutbox()
	first, transport := newSuggestionTestBot(t, store, nil)
	invocation := commands.Invocation{GuildID: "123456789012345678", UserID: "345678901234567890", RequestID: "456789012345678901"}
	if err := first.PublishSuggestion(context.Background(), invocation, "A durable suggestion for restart testing"); err != nil {
		t.Fatal(err)
	}
	if transport.calls.Load() != 1 {
		t.Fatalf("first bot send count=%d, want 1", transport.calls.Load())
	}
	second, secondTransport := newSuggestionTestBot(t, store, nil)
	if err := second.PublishSuggestion(context.Background(), invocation, "A durable suggestion for restart testing"); err != nil {
		t.Fatal(err)
	}
	if secondTransport.calls.Load() != 0 {
		t.Fatalf("recreated bot resent durable delivery %d times", secondTransport.calls.Load())
	}
	item, found, err := store.GetSuggestion(context.Background(), invocation.GuildID, invocation.UserID, invocation.RequestID)
	if err != nil || !found || item.State != "delivered" || item.Message.Content != "" || item.DiscordMessageID != "234567890123456789" {
		t.Fatalf("durable receipt=%+v found=%v err=%v", item, found, err)
	}
}

func TestAmbiguousSuggestionDeliveryIsNeverAutomaticallyRetried(t *testing.T) {
	store := newMemorySuggestionOutbox()
	first, transport := newSuggestionTestBot(t, store, errors.New("simulated ambiguous Discord response"))
	invocation := commands.Invocation{GuildID: "123456789012345678", UserID: "345678901234567890", RequestID: "456789012345678901"}
	if err := first.PublishSuggestion(context.Background(), invocation, "A suggestion with an uncertain outcome"); err == nil {
		t.Fatal("ambiguous delivery was reported successful")
	}
	second, secondTransport := newSuggestionTestBot(t, store, nil)
	if err := second.PublishSuggestion(context.Background(), invocation, "A suggestion with an uncertain outcome"); err == nil {
		t.Fatal("unknown delivery was replayed as confirmed")
	}
	if transport.calls.Load() != 1 || secondTransport.calls.Load() != 0 {
		t.Fatalf("Discord send counts first=%d restarted=%d", transport.calls.Load(), secondTransport.calls.Load())
	}
	item, found, err := store.GetSuggestion(context.Background(), invocation.GuildID, invocation.UserID, invocation.RequestID)
	if err != nil || !found || item.State != "unknown" {
		t.Fatalf("ambiguous receipt=%+v found=%v err=%v", item, found, err)
	}
}

func newSuggestionTestBot(t *testing.T, store database.SuggestionOutboxStore, sendErr error) (*Bot, *suggestionRoundTripper) {
	t.Helper()
	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	state := discordgo.NewState()
	state.Ready.User = &discordgo.User{ID: "123456789012345670"}
	permissions := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
	if err := state.GuildAdd(&discordgo.Guild{ID: "123456789012345678", Roles: []*discordgo.Role{{ID: "123456789012345678", Permissions: permissions}},
		Members: []*discordgo.Member{{GuildID: "123456789012345678", User: &discordgo.User{ID: "123456789012345670"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := state.ChannelAdd(&discordgo.Channel{ID: "234567890123456780", GuildID: "123456789012345678", Type: discordgo.ChannelTypeGuildText}); err != nil {
		t.Fatal(err)
	}
	session.State = state
	transport := &suggestionRoundTripper{err: sendErr}
	session.Client = &http.Client{Transport: transport}
	bot := &Bot{session: session, registry: commands.NewRegistry(), config: config.Config{SuggestionChannelID: "234567890123456780"}, suggestionRequests: make(map[string]*suggestionRequest)}
	if err := bot.RegisterSuggestionOutbox(store); err != nil {
		t.Fatal(err)
	}
	return bot, transport
}
