package commands

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	ErrSoundboardVoiceRequired = errors.New("soundboard playback requires a shared voice channel")
	ErrSoundboardUnavailable   = errors.New("soundboard is unavailable")
	ErrSoundboardSoundMissing  = errors.New("soundboard sound is not available in this server")
)

// SoundboardSound contains only the display name and stable Discord sound ID.
type SoundboardSound struct {
	ID   string
	Name string
}

// SoundboardService lists sounds available in one guild and plays one of them
// after validating the caller and bot voice state.
type SoundboardService interface {
	Sounds(context.Context, string) ([]SoundboardSound, error)
	Play(context.Context, string, string, string) error
}

// RegisterSoundboardCommands adds a slash/prefix/mention interface to the
// current guild's native Discord soundboard. It never accepts arbitrary URLs.
func (r *Registry) RegisterSoundboardCommands(service SoundboardService) error {
	if r == nil || service == nil {
		return ErrInvalidCommand
	}
	return r.Register(Definition{Name: "soundboard", Description: "List and play sounds available in this server's Discord soundboard.", Ephemeral: true,
		Subcommands: []SubcommandDefinition{
			{Name: "list", Description: "List this server's sounds and Discord default sounds."},
			{Name: "play", Description: "Play a sound while you and Neko-Tori share a voice channel.", Options: []OptionDefinition{{
				Name: "sound_id", Description: "Sound ID from /soundboard list.", Type: OptionString, Required: true,
			}}},
		},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" {
				return "The soundboard is available only inside a server.", nil
			}
			if len(args) == 1 && args[0] == "list" {
				sounds, err := service.Sounds(ctx, invocation.GuildID)
				if err != nil {
					return "I couldn't load this server's soundboard right now.", nil
				}
				if len(sounds) == 0 {
					return "This server has no available soundboard sounds right now.", nil
				}
				sort.Slice(sounds, func(i, j int) bool {
					if strings.EqualFold(sounds[i].Name, sounds[j].Name) {
						return sounds[i].ID < sounds[j].ID
					}
					return strings.ToLower(sounds[i].Name) < strings.ToLower(sounds[j].Name)
				})
				var lines []string
				for _, sound := range sounds {
					if !validSoundboardID(sound.ID) || strings.TrimSpace(sound.Name) == "" || !utf8.ValidString(sound.Name) || len([]rune(sound.Name)) > 64 {
						return "The soundboard returned an invalid sound entry, so I stopped before displaying partial results.", nil
					}
					name := strings.NewReplacer("@", "@\u200b", "`", "ˋ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(sound.Name))
					line := fmt.Sprintf("• **%s** — `%s`", name, sound.ID)
					if len(strings.Join(append(lines, line), "\n")) > 1_700 {
						break
					}
					lines = append(lines, line)
					if len(lines) == 25 {
						break
					}
				}
				if len(lines) == 0 {
					return "No sound entries could be displayed safely.", nil
				}
				return "**This server's Discord soundboard**\n" + strings.Join(lines, "\n") + "\nUse `/soundboard play` with one of these IDs while we're together in voice.", nil
			}
			if len(args) != 2 || args[0] != "play" || !validSoundboardID(args[1]) {
				return "Use `/soundboard list`, then `/soundboard play` with a listed sound ID.", nil
			}
			if err := service.Play(ctx, invocation.GuildID, invocation.UserID, args[1]); err != nil {
				switch {
				case errors.Is(err, ErrSoundboardVoiceRequired):
					return "Join the same voice channel as me before asking me to play a sound.", nil
				case errors.Is(err, ErrSoundboardSoundMissing):
					return "That sound is no longer available in this server. Run `/soundboard list` to refresh the IDs.", nil
				default:
					return "I couldn't play that sound. Check that Soundboard is allowed in this voice channel and try again.", nil
				}
			}
			return "Sound played. Keep the volume considerate for everyone in voice.", nil
		}})
}

func validSoundboardID(value string) bool {
	if len(value) == 0 || len(value) > 20 {
		return false
	}
	for _, r := range value {
		if !unicode.IsDigit(r) || r > unicode.MaxASCII {
			return false
		}
	}
	return true
}
