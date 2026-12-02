package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type reminderRESTStub struct{ requests []struct{ path, body string } }

func (r *reminderRESTStub) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	r.requests = append(r.requests, struct{ path, body string }{path: request.URL.Path, body: string(body)})
	response := `{"id":"dm-channel","type":1}`
	if strings.HasSuffix(request.URL.Path, "/messages") {
		response = `{"id":"dm-message","channel_id":"dm-channel"}`
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(response)), Request: request}, nil
}

func TestDiscordReminderSenderUsesPrivateDMAndDisablesMentions(t *testing.T) {
	session, err := discordgo.New("Bot synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	recorder := &reminderRESTStub{}
	session.Client = &http.Client{Transport: recorder}
	if err := (discordReminderSender{session: session}).SendReminder(context.Background(), "123456789012345678", "hello @everyone"); err != nil {
		t.Fatal(err)
	}
	if len(recorder.requests) != 2 || !strings.HasSuffix(recorder.requests[0].path, "/users/@me/channels") ||
		!strings.HasSuffix(recorder.requests[1].path, "/channels/dm-channel/messages") {
		t.Fatalf("reminder REST destinations=%+v", recorder.requests)
	}
	var message discordgo.MessageSend
	if err := json.Unmarshal([]byte(recorder.requests[1].body), &message); err != nil {
		t.Fatal(err)
	}
	if message.Content != "⏰ Reminder: hello @everyone" || message.AllowedMentions == nil ||
		len(message.AllowedMentions.Parse) != 0 || len(message.AllowedMentions.Users) != 0 || len(message.AllowedMentions.Roles) != 0 {
		t.Fatalf("reminder payload could mention users: %+v", message)
	}
}
