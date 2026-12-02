package bot

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/bwmarrin/discordgo"
)

type soundboardRoundTripper struct {
	calls []string
	body  string
}

func (r *soundboardRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(request.Body)
	r.calls = append(r.calls, request.Method+" "+request.URL.Path+" "+string(body))
	response := `[{"sound_id":"1","name":"Chime","available":true}]`
	if strings.Contains(request.URL.Path, "/guilds/") {
		response = `[{"sound_id":"623456789012345678","name":"Purr","guild_id":"323456789012345678","available":true}]`
	}
	if strings.HasSuffix(request.URL.Path, "/send-soundboard-sound") {
		response = "{}"
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)), Request: request}, nil
}

func newSoundboardTestSession(t *testing.T, transport *soundboardRoundTripper) *discordgo.Session {
	t.Helper()
	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatal(err)
	}
	state := discordgo.NewState()
	state.Ready.User = &discordgo.User{ID: "223456789012345678"}
	permissions := int64(discordgo.PermissionUseSoundboard | discordgo.PermissionVoiceSpeak)
	if err := state.GuildAdd(&discordgo.Guild{ID: "323456789012345678", OwnerID: "423456789012345678",
		Roles: []*discordgo.Role{{ID: "323456789012345678"}, {ID: "role-bot", Permissions: permissions}},
		Members: []*discordgo.Member{
			{GuildID: "323456789012345678", User: &discordgo.User{ID: "223456789012345678"}, Roles: []string{"role-bot"}},
			{GuildID: "323456789012345678", User: &discordgo.User{ID: "423456789012345678"}},
		}, VoiceStates: []*discordgo.VoiceState{
			{GuildID: "323456789012345678", UserID: "223456789012345678", ChannelID: "523456789012345678"},
			{GuildID: "323456789012345678", UserID: "423456789012345678", ChannelID: "523456789012345678"},
		}}); err != nil {
		t.Fatal(err)
	}
	if err := state.ChannelAdd(&discordgo.Channel{ID: "523456789012345678", GuildID: "323456789012345678", Type: discordgo.ChannelTypeGuildVoice}); err != nil {
		t.Fatal(err)
	}
	session.State = state
	session.Client = &http.Client{Transport: transport}
	return session
}

func TestDiscordSoundboardServiceListsAndPlaysGuildSound(t *testing.T) {
	transport := &soundboardRoundTripper{}
	service := &discordSoundboardService{session: newSoundboardTestSession(t, transport)}
	sounds, err := service.Sounds(context.Background(), "323456789012345678")
	if err != nil || len(sounds) != 2 || sounds[0].ID != "1" || sounds[0].Name != "Chime" ||
		sounds[1].ID != "623456789012345678" || sounds[1].Name != "Purr" {
		t.Fatalf("sounds=%+v err=%v requests=%v", sounds, err, transport.calls)
	}
	if err := service.Play(context.Background(), "323456789012345678", "423456789012345678", "1"); err != nil {
		t.Fatalf("play sound: %v requests=%v", err, transport.calls)
	}
	if len(transport.calls) != 5 || !strings.Contains(transport.calls[4], "POST /api/v10/channels/523456789012345678/send-soundboard-sound {\"sound_id\":\"1\"}") {
		t.Fatalf("unexpected Discord requests: %v", transport.calls)
	}
}

func TestDiscordSoundboardServiceRejectsVoiceAndMalformedResponses(t *testing.T) {
	transport := &soundboardRoundTripper{}
	session := newSoundboardTestSession(t, transport)
	service := &discordSoundboardService{session: session}
	session.State.Guilds[0].VoiceStates[0].ChannelID = ""
	if err := service.Play(context.Background(), "323456789012345678", "423456789012345678", "123456789012345678"); err != commands.ErrSoundboardVoiceRequired {
		t.Fatalf("play without bot voice returned %v", err)
	}
	if len(transport.calls) != 0 {
		t.Fatalf("voice validation sent unexpected request: %v", transport.calls)
	}
	session.State.Guilds[0].VoiceStates[0].ChannelID = "523456789012345678"
	transport.body = "[]"
	transport.calls = nil
	// An invalid guild response fails closed and never reaches the play endpoint.
	transportResponse := &soundboardStaticResponseRoundTripper{body: `[{"sound_id":"bad","name":"Chime","available":true}]`}
	session.Client = &http.Client{Transport: transportResponse}
	if _, err := service.Sounds(context.Background(), "323456789012345678"); err == nil {
		t.Fatal("malformed sound IDs were accepted")
	}
}

func TestDiscordSoundboardServiceRejectsMissingChannelPermissionBeforeREST(t *testing.T) {
	transport := &soundboardRoundTripper{}
	session := newSoundboardTestSession(t, transport)
	session.State.Guilds[0].OwnerID = ""
	service := &discordSoundboardService{session: session}
	if err := service.Play(context.Background(), "323456789012345678", "423456789012345678", "123456789012345678"); err != commands.ErrSoundboardUnavailable {
		t.Fatalf("play without USE_SOUNDBOARD permission returned %v", err)
	}
	if len(transport.calls) != 0 {
		t.Fatalf("permission-denied playback reached Discord REST: %v", transport.calls)
	}
}

func TestDiscordSoundboardServiceRejectsMutedInvoker(t *testing.T) {
	transport := &soundboardRoundTripper{}
	session := newSoundboardTestSession(t, transport)
	session.State.Guilds[0].VoiceStates[1].SelfDeaf = true
	service := &discordSoundboardService{session: session}
	if err := service.Play(context.Background(), "323456789012345678", "423456789012345678", "1"); err != commands.ErrSoundboardUnavailable {
		t.Fatalf("play for self-deafened invoker returned %v", err)
	}
	if len(transport.calls) != 0 {
		t.Fatalf("muted invoker playback reached Discord REST: %v", transport.calls)
	}
}

type soundboardStaticResponseRoundTripper struct{ body string }

func (r *soundboardStaticResponseRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(r.body)), Request: request}, nil
}
