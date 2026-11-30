package database

import (
	"context"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

type autoModRequester struct {
	requests []v1.Request
	response v1.Response
}

func (r *autoModRequester) Do(_ context.Context, request v1.Request) (v1.Response, error) {
	r.requests = append(r.requests, request)
	r.response.RequestID = request.RequestID
	r.response.Version = v1.Version
	r.response.OK = true
	return r.response, nil
}

func TestAutoModAdapterScopesGuildAndValidatesResponses(t *testing.T) {
	requester := &autoModRequester{response: v1.Response{AutoModConfig: &v1.AutoModConfig{
		GuildID: "123456789012345678", Version: 2, Enabled: true, Updated: time.Now().UTC(),
	}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	config, err := db.AutoModConfig(context.Background(), "123456789012345678")
	if err != nil || config.Version != 2 || len(requester.requests) != 1 || requester.requests[0].Operation != "moderation-automod" ||
		requester.requests[0].Namespace != "nekotori" || requester.requests[0].GuildID != config.GuildID || requester.requests[0].AutoModAction != "get-config" {
		t.Fatalf("config=%+v request=%+v err=%v", config, requester.requests, err)
	}
	if _, err := db.AutoModConfig(context.Background(), "not-a-discord-id"); err == nil {
		t.Fatal("invalid guild ID was accepted")
	}
}

func TestAutoModAdapterRecordsOnlyContentFreeEvents(t *testing.T) {
	event := v1.AutoModEvent{GuildID: "123456789012345678", MessageID: "223456789012345678", ChannelID: "323456789012345678",
		UserID: "423456789012345678", RuleID: "invite-link", ObservedAt: time.Now().UTC()}
	responseEvent := event
	responseEvent.Ordinal = 1
	requester := &autoModRequester{response: v1.Response{AutoModEvents: []v1.AutoModEvent{responseEvent}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordAutoModDetection(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	request := requester.requests[0]
	if request.AutoModEvent == nil || request.AutoModEvent.MessageID != event.MessageID || request.Operation != "moderation-automod" ||
		request.AutoModEvent.RuleID != event.RuleID {
		t.Fatalf("event request=%+v", request)
	}
}

func TestAutoModAdapterRejectsMalformedSuccessfulResponses(t *testing.T) {
	requester := &autoModRequester{response: v1.Response{AutoModConfig: &v1.AutoModConfig{
		GuildID: "123456789012345678", Version: 1, Enabled: true, Updated: time.Now().UTC(),
		Rules: []v1.AutoModRule{{ID: "unrecognized", Enabled: true, Threshold: 1}},
	}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AutoModConfig(context.Background(), "123456789012345678"); err == nil {
		t.Fatal("unrecognized rule in successful response was accepted")
	}
	requester.response.AutoModConfig = nil
	requester.response.AutoModEvents = []v1.AutoModEvent{{GuildID: "123456789012345678", MessageID: "223456789012345678",
		ChannelID: "323456789012345678", UserID: "423456789012345678", RuleID: "invite-link", ObservedAt: time.Now().UTC()}}
	if _, _, err := db.RecordAutoModDetection(context.Background(), v1.AutoModEvent{GuildID: "123456789012345678",
		MessageID: "223456789012345678", ChannelID: "323456789012345678", UserID: "423456789012345678",
		RuleID: "invite-link", ObservedAt: time.Now().UTC()}); err == nil {
		t.Fatal("incomplete detection response was accepted")
	}
}
