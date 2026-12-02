package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

func TestSuggestionOutboxAdapterUsesBoundedGuildScopedProtocol(t *testing.T) {
	const guildID, userID, interactionID, channelID = "223456789012345678", "323456789012345678", "423456789012345678", "523456789012345678"
	message := nekodbv1.SuggestionDeliveryMessage{GuildID: guildID, RequestID: interactionID, UserID: userID,
		ChannelID: channelID, Content: "A well-formed suggestion for persistent delivery.", CreatedAt: time.Now().UTC()}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "suggestion-outbox", Kind: "suggestion.delivery.v1"}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := db.EnqueueSuggestion(context.Background(), message); err != nil || duplicate {
		t.Fatalf("enqueue duplicate=%v err=%v", duplicate, err)
	}
	request := requester.request
	if err := nekodbv1.ValidateRequest(request); err != nil || request.Operation != "command-execute" || request.Command != "suggestion-outbox" ||
		request.Namespace != "nekotori" || request.GuildID != guildID || request.UserID != userID || request.SuggestionAction != "enqueue" ||
		request.SuggestionDelivery == nil || request.SuggestionDelivery.RequestID != interactionID || request.SuggestionDelivery.Content != message.Content {
		t.Fatalf("invalid durable enqueue request=%+v validation=%v", request, err)
	}

	created := time.Now().UTC()
	digest := sha256.Sum256([]byte("synthetic receipt digest"))
	item := nekodbv1.SuggestionDeliveryItem{Message: message, State: "pending", Digest: hex.EncodeToString(digest[:]),
		CreatedAt: created, ExpiresAt: created.Add(7 * 24 * time.Hour)}
	item.Message.CreatedAt = created
	result := nekodbv1.CommandResult{Name: "suggestion-outbox", Kind: "suggestion.delivery.v1", SuggestionDelivery: &item}
	requester.response.CommandResult = &result
	got, found, err := db.GetSuggestion(context.Background(), guildID, userID, interactionID)
	if err != nil || !found || got.State != "pending" || got.Message.GuildID != guildID {
		t.Fatalf("read suggestion=%+v found=%v err=%v", got, found, err)
	}
	request = requester.request
	if request.SuggestionAction != "get" || request.SuggestionMessageID != interactionID || request.UserID != userID || request.SuggestionDelivery != nil {
		t.Fatalf("suggestion read escaped scope: %+v", request)
	}

	wrong := item
	wrong.Message.UserID = "623456789012345678"
	result.SuggestionDelivery = &wrong
	requester.response.CommandResult = &result
	if _, _, err := db.GetSuggestion(context.Background(), guildID, userID, interactionID); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-user suggestion response error=%v", err)
	}
	for _, invalid := range []nekodbv1.SuggestionDeliveryMessage{
		{GuildID: guildID, RequestID: "not-a-snowflake", UserID: userID, ChannelID: channelID, Content: message.Content, CreatedAt: created},
		{GuildID: guildID, RequestID: interactionID, UserID: userID, ChannelID: channelID, Content: "short", CreatedAt: created},
	} {
		if _, err := db.EnqueueSuggestion(context.Background(), invalid); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid suggestion message %+v error=%v", invalid, err)
		}
	}
}
