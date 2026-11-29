package modmail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestDiscordGoTransportRequiresPrivateGuildTextChannelAndBotPermissions(t *testing.T) {
	for _, test := range []struct {
		name    string
		private bool
		wantErr bool
	}{
		{name: "private channel", private: true, wantErr: false},
		{name: "everyone can view", private: false, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			everyoneDeny := int64(0)
			if test.private {
				everyoneDeny = int64(discordgo.PermissionViewChannel)
			}
			channelBody, err := json.Marshal(&discordgo.Channel{ID: "200", GuildID: "100", Type: discordgo.ChannelTypeGuildText,
				PermissionOverwrites: []*discordgo.PermissionOverwrite{
					{ID: "100", Type: discordgo.PermissionOverwriteTypeRole, Deny: everyoneDeny},
					{ID: "bot-role", Type: discordgo.PermissionOverwriteTypeRole, Allow: int64(discordgo.PermissionViewChannel)},
				}})
			if err != nil {
				t.Fatal(err)
			}
			session, err := discordgo.New("Bot synthetic")
			if err != nil {
				t.Fatal(err)
			}
			session.State.User = &discordgo.User{ID: "bot"}
			stateChannel := &discordgo.Channel{ID: "200", GuildID: "100", Type: discordgo.ChannelTypeGuildText,
				PermissionOverwrites: []*discordgo.PermissionOverwrite{
					{ID: "100", Type: discordgo.PermissionOverwriteTypeRole, Deny: everyoneDeny},
					{ID: "bot-role", Type: discordgo.PermissionOverwriteTypeRole, Allow: int64(discordgo.PermissionViewChannel)},
				}}
			if err := session.State.GuildAdd(&discordgo.Guild{ID: "100", OwnerID: "999",
				Roles:    []*discordgo.Role{{ID: "100", Permissions: discordgo.PermissionViewChannel}, {ID: "bot-role", Permissions: discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks}},
				Channels: []*discordgo.Channel{stateChannel}, Members: []*discordgo.Member{{GuildID: "100", User: &discordgo.User{ID: "bot"}, Roles: []string{"bot-role"}}},
			}); err != nil {
				t.Fatal(err)
			}
			session.Client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				var body string
				switch {
				case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/channels/200"):
					body = string(channelBody)
				case request.Method == http.MethodGet && strings.HasSuffix(request.URL.Path, "/guilds/100/roles"):
					body = `[{"id":"100","permissions":"1024"}]`
				default:
					return nil, fmt.Errorf("unexpected request %s %s", request.Method, request.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})}
			transport, err := NewDiscordGoTransport(session)
			if err != nil {
				t.Fatal(err)
			}
			err = transport.ValidateDestination(context.Background(), "100", "200")
			if test.wantErr && err == nil {
				t.Fatal("public @everyone destination was accepted")
			}
			if !test.wantErr && err != nil {
				t.Fatalf("valid private channel was rejected: %v", err)
			}
		})
	}
}

func TestDiscordGoTransportEmbedDisablesMentionsAndReturnsMessageReference(t *testing.T) {
	var requestBody []byte
	session, err := discordgo.New("Bot synthetic")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || !strings.HasSuffix(request.URL.Path, "/channels/200/messages") {
			t.Fatalf("unexpected Discord REST request: %s %s", request.Method, request.URL.Path)
		}
		requestBody, _ = io.ReadAll(request.Body)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(bytes.NewBufferString(`{"id":"400"}`)), Request: request}, nil
	})}
	transport, err := NewDiscordGoTransport(session)
	if err != nil {
		t.Fatal(err)
	}
	messageID, err := transport.Forward(context.Background(), "200", ForwardedMessage{
		MessageID: "600", UserID: "300", Username: "Neko", Content: "hello @everyone",
		Attachments: []Attachment{{Name: "proof (1).png", URL: "https://cdn.discordapp.com/attachments/1/2/proof.png"}},
	})
	if err != nil || messageID != "400" {
		t.Fatalf("message ID=%q err=%v", messageID, err)
	}
	body := string(requestBody)
	if !strings.Contains(body, "@\u200b") || strings.Contains(body, `"parse":["everyone"]`) ||
		!strings.Contains(body, "cdn.discordapp.com/attachments") || !strings.Contains(body, "Source message") {
		t.Fatalf("unexpected forwarded Discord embed payload: %s", body)
	}
}

func TestDiscordGoTransportSendsStaffReplyAsMentionSafeDM(t *testing.T) {
	var messageBody []byte
	session, err := discordgo.New("Bot synthetic")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/users/@me/channels"):
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{"id":"200"}`)), Request: request}, nil
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/channels/200/messages"):
			messageBody, _ = io.ReadAll(request.Body)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{"id":"700"}`)), Request: request}, nil
		default:
			return nil, fmt.Errorf("unexpected Discord REST request: %s %s", request.Method, request.URL.Path)
		}
	})}
	transport, err := NewDiscordGoTransport(session)
	if err != nil {
		t.Fatal(err)
	}
	id, err := transport.Reply(context.Background(), "300", "Please ignore @everyone and meet us soon.")
	if err != nil || id != "700" {
		t.Fatalf("DM reference=%q err=%v", id, err)
	}
	body := string(messageBody)
	if !strings.Contains(body, "moderation team replied") || !strings.Contains(body, "@everyone") || strings.Contains(body, `"parse":["everyone"]`) {
		t.Fatalf("unexpected reply payload: %s", body)
	}
	var payload struct {
		AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
	}
	if err := json.Unmarshal(messageBody, &payload); err != nil || payload.AllowedMentions == nil || len(payload.AllowedMentions.Parse) != 0 {
		t.Fatalf("reply allowed_mentions=%+v err=%v", payload.AllowedMentions, err)
	}
}
