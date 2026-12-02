package commands

import (
	"context"
	"strings"
	"testing"
)

type fakeSoundboard struct {
	sounds   []SoundboardSound
	playErr  error
	lastPlay []string
}

func (s *fakeSoundboard) Sounds(_ context.Context, guildID string) ([]SoundboardSound, error) {
	if guildID == "" {
		return nil, ErrInvalidCommand
	}
	return append([]SoundboardSound(nil), s.sounds...), nil
}

func (s *fakeSoundboard) Play(_ context.Context, guildID, userID, soundID string) error {
	s.lastPlay = []string{guildID, userID, soundID}
	return s.playErr
}

func TestSoundboardCommandListsSanitizedGuildSoundsAndReusesPlayService(t *testing.T) {
	service := &fakeSoundboard{sounds: []SoundboardSound{
		{ID: "223456789012345679", Name: "Zebra"},
		{ID: "123456789012345678", Name: "@everyone bell"},
	}}
	registry := NewRegistry()
	if err := registry.RegisterSoundboardCommands(service); err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("soundboard")
	if !ok || !definition.Ephemeral || len(definition.Subcommands) != 2 || definition.Subcommands[0].Name != "list" || definition.Subcommands[1].Name != "play" ||
		len(definition.Subcommands[1].Options) != 1 || definition.Subcommands[1].Options[0].Name != "sound_id" {
		t.Fatalf("soundboard command definition=%+v exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "323456789012345678", UserID: "423456789012345678", RequestID: "523456789012345678"})
	list, found, err := registry.Execute(ctx, "soundboard", []string{"list"})
	if err != nil || !found || !strings.Contains(list, "@\u200beveryone bell") || strings.Index(list, "@\u200beveryone bell") > strings.Index(list, "Zebra") {
		t.Fatalf("soundboard list=%q found=%v err=%v", list, found, err)
	}
	played, found, err := registry.Execute(ctx, "soundboard", []string{"play", "123456789012345678"})
	if err != nil || !found || !strings.Contains(played, "Sound played") || len(service.lastPlay) != 3 ||
		service.lastPlay[0] != "323456789012345678" || service.lastPlay[1] != "423456789012345678" || service.lastPlay[2] != "123456789012345678" {
		t.Fatalf("soundboard play=%q found=%v args=%v err=%v", played, found, service.lastPlay, err)
	}
	service.playErr = ErrSoundboardVoiceRequired
	voiceError, found, err := registry.Execute(ctx, "soundboard", []string{"play", "123456789012345678"})
	if err != nil || !found || !strings.Contains(voiceError, "same voice channel") {
		t.Fatalf("voice error response=%q found=%v err=%v", voiceError, found, err)
	}
	service.playErr = ErrSoundboardSoundMissing
	missing, found, err := registry.Execute(ctx, "soundboard", []string{"play", "123456789012345678"})
	if err != nil || !found || !strings.Contains(missing, "no longer available") {
		t.Fatalf("missing sound response=%q found=%v err=%v", missing, found, err)
	}
}

func TestSoundboardCommandFailsClosedForInvalidInvocationAndArguments(t *testing.T) {
	registry := NewRegistry()
	if err := registry.RegisterSoundboardCommands(&fakeSoundboard{}); err != nil {
		t.Fatal(err)
	}
	if response, found, err := registry.Execute(context.Background(), "soundboard", []string{"list"}); err != nil || !found || !strings.Contains(response, "only inside a server") {
		t.Fatalf("DM soundboard response=%q found=%v err=%v", response, found, err)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "323456789012345678", UserID: "423456789012345678"})
	for _, args := range [][]string{{}, {"unknown"}, {"play", "https://example.invalid/sound"}, {"list", "extra"}} {
		response, found, err := registry.Execute(ctx, "soundboard", args)
		if err != nil || !found || !strings.Contains(response, "soundboard list") {
			t.Errorf("invalid soundboard args=%v response=%q found=%v err=%v", args, response, found, err)
		}
	}
}
