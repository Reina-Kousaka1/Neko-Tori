package gaming

import (
	"context"
	"strings"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
)

type LookupService interface {
	Lookup(context.Context, string, string) (Profile, error)
}

type RainbowLookupService interface {
	LookupRainbow(context.Context, string, string) (Profile, error)
}

var gameNames = []struct{ name, label string }{
	{"fortnite", "Fortnite"}, {"valorant", "VALORANT"}, {"rainbow", "Rainbow Six Siege"},
	{"overwatch", "Overwatch 2"}, {"osu", "osu!"},
}

func RegisterCommands(registry *commands.Registry, service LookupService) error {
	if registry == nil || service == nil {
		return commands.ErrInvalidCommand
	}
	for _, game := range gameNames {
		game := game
		options := []commands.OptionDefinition{{Name: "username", Description: "Player name or game ID.", Type: commands.OptionString, Required: true}}
		if game.name == "rainbow" {
			options = append(options, commands.OptionDefinition{Name: "platform", Description: "Ubisoft account platform; defaults to PC.", Type: commands.OptionString,
				Choices: []commands.OptionChoice{{Name: "PC", Value: "uplay"}, {Name: "PlayStation", Value: "psn"}, {Name: "Xbox", Value: "xbl"}}})
		}
		err := registry.Register(commands.Definition{
			Name: game.name, Description: "Look up public " + game.label + " player statistics.", Ephemeral: true,
			Options: options,
			EmbedHandler: func(ctx context.Context, args []string) (commands.EmbedResponse, error) {
				if len(args) == 0 {
					return notice(game.label, "Provide one valid player name or ID."), nil
				}
				playerArgs := args
				platform := "uplay"
				if game.name == "rainbow" && len(args) > 1 {
					candidate := strings.ToLower(args[len(args)-1])
					switch candidate {
					case "pc", "uplay", "playstation", "psn", "xbox", "xbl":
						platform = candidate
						playerArgs = args[:len(args)-1]
					}
				}
				player := strings.TrimSpace(strings.Join(playerArgs, " "))
				if player == "" {
					return notice(game.label, "Provide one valid player name or ID."), nil
				}
				var profile Profile
				var err error
				if game.name == "rainbow" {
					if rainbowService, ok := service.(RainbowLookupService); ok {
						profile, err = rainbowService.LookupRainbow(ctx, player, platform)
					} else {
						profile, err = service.Lookup(ctx, game.name, player)
					}
				} else {
					profile, err = service.Lookup(ctx, game.name, player)
				}
				if err != nil {
					return notice(game.label, userMessage(game.name, err)), nil
				}
				if profile.Validate() != nil {
					return notice(game.label, "The stats provider returned an incomplete response. Please try again later."), nil
				}
				fields := make([]commands.EmbedField, 0, len(profile.Metrics)+1)
				for _, metric := range profile.Metrics {
					fields = append(fields, commands.EmbedField{Name: safeText(metric.Name, 256), Value: safeText(metric.Value, 1024), Inline: true})
				}
				fields = append(fields, commands.EmbedField{Name: "Data source", Value: safeText(profile.Source, 256), Inline: false})
				return commands.EmbedResponse{Title: game.label + " · Player Stats", Description: "Public stats for **" + safeText(profile.Player, 100) + "**", Color: 0x7B4B94, Fields: fields}, nil
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func notice(game, message string) commands.EmbedResponse {
	return commands.EmbedResponse{Title: game + " · Stats unavailable", Description: message, Color: 0x8B6B45}
}

func userMessage(game string, err error) string {
	switch err {
	case ErrInvalidPlayer:
		return "That player name or ID is invalid or too long."
	case ErrNotConfigured:
		if game == "fortnite" {
			return "Fortnite lookup is not configured. An authorized Fortnite-API.com API key is required."
		}
		if game == "rainbow" {
			return "Rainbow Six Siege lookup is not configured. An Arenyze API key is required."
		}
		return "osu! lookup is not configured. The official osu! API client ID and client secret are required."
	case ErrUnavailable:
		if game == "valorant" {
			return "Public lookup by Riot ID is unavailable. Riot requires player authorization (RSO) for personal VALORANT stats; this bot has no player-linking flow."
		}
		return "This game's public statistics lookup is unavailable."
	case ErrNotFound:
		return "No public profile or statistics were found for that player. Check the identifier and profile visibility."
	case ErrRateLimited:
		return "The stats provider rate-limited this request. Please wait a little before trying again."
	case ErrTimeout:
		return "The stats provider took too long to respond. Please try again shortly."
	case ErrNoPublicStats:
		return "The provider has no public statistics for that profile or game mode."
	default:
		return "The stats provider is temporarily unavailable. No statistics were returned."
	}
}

func safeText(value string, limit int) string {
	value = strings.ReplaceAll(value, "@", "@\u200b")
	for _, marker := range []string{"\\", "`", "*", "_", "~", "|"} {
		value = strings.ReplaceAll(value, marker, "\\"+marker)
	}
	value = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, value)
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) > limit {
		value = string(runes[:limit])
	}
	if value == "" {
		return "Unavailable"
	}
	return value
}
