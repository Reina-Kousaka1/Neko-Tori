package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/bwmarrin/discordgo"
)

const maxSoundboardEntries = 64

// Discord's Soundboard REST endpoints require API v10. The currently vendored
// DiscordGo release still defaults unrelated requests to API v9, so these
// endpoints opt into v10 explicitly without changing the gateway's global API.
const discordSoundboardAPI = "https://discord.com/api/v10/"

type discordSoundboardService struct {
	session *discordgo.Session
}

type discordSoundboardEntry struct {
	ID        string `json:"sound_id"`
	Name      string `json:"name"`
	GuildID   string `json:"guild_id"`
	Available bool   `json:"available"`
}

// Sounds reads only official Discord defaults and sounds belonging to the
// requested guild. It does not expose third-party server sounds or sound URLs.
func (s *discordSoundboardService) Sounds(ctx context.Context, guildID string) ([]commands.SoundboardSound, error) {
	if s == nil || s.session == nil || s.session.State == nil || !isDiscordSnowflake(guildID) || ctx == nil {
		return nil, commands.ErrSoundboardUnavailable
	}
	defaultEntries, err := s.fetch(ctx, discordSoundboardAPI+"soundboard-default-sounds", "default-soundboard-sounds", "")
	if err != nil {
		return nil, commands.ErrSoundboardUnavailable
	}
	guildRoute := discordSoundboardAPI + "guilds/" + url.PathEscape(guildID) + "/soundboard-sounds"
	guildEntries, err := s.fetch(ctx, guildRoute, "guild-soundboard-sounds", guildID)
	if err != nil {
		return nil, commands.ErrSoundboardUnavailable
	}
	entries := make([]commands.SoundboardSound, 0, len(defaultEntries)+len(guildEntries))
	for _, entry := range append(defaultEntries, guildEntries...) {
		if !entry.Available || !validDiscordSound(entry.ID, entry.Name) || entry.GuildID != "" && entry.GuildID != guildID {
			continue
		}
		entries = append(entries, commands.SoundboardSound{ID: entry.ID, Name: entry.Name})
		if len(entries) > maxSoundboardEntries {
			return nil, commands.ErrSoundboardUnavailable
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if strings.EqualFold(entries[i].Name, entries[j].Name) {
			return entries[i].ID < entries[j].ID
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}

func (s *discordSoundboardService) fetch(ctx context.Context, endpoint, bucket, expectedGuild string) ([]discordSoundboardEntry, error) {
	body, err := s.session.RequestWithBucketID("GET", endpoint, nil, bucket, discordgo.WithContext(ctx))
	if err != nil || len(body) == 0 || len(body) > 64*1024 {
		return nil, errors.New("soundboard response unavailable")
	}
	var entries []discordSoundboardEntry
	if err := json.Unmarshal(body, &entries); err != nil || len(entries) > maxSoundboardEntries {
		return nil, errors.New("soundboard response invalid")
	}
	for _, entry := range entries {
		if !validDiscordSound(entry.ID, entry.Name) || expectedGuild == "" && entry.GuildID != "" ||
			expectedGuild != "" && entry.GuildID != expectedGuild {
			return nil, errors.New("soundboard response identity invalid")
		}
	}
	return entries, nil
}

// Play requires the invoking member and the bot to share an ordinary voice
// channel, verifies effective channel permissions, and then calls Discord's
// documented Send Soundboard Sound endpoint with an ID from that server.
// See https://discord.com/developers/docs/resources/soundboard#send-soundboard-sound.
func (s *discordSoundboardService) Play(ctx context.Context, guildID, userID, soundID string) error {
	if s == nil || s.session == nil || s.session.State == nil || ctx == nil || !isDiscordSnowflake(guildID) ||
		!isDiscordSnowflake(userID) || !isDiscordSoundID(soundID) || s.session.State.User == nil || s.session.State.User.ID == "" {
		return commands.ErrSoundboardUnavailable
	}
	userVoice, err := s.session.State.VoiceState(guildID, userID)
	if err != nil || userVoice == nil || userVoice.ChannelID == "" {
		return commands.ErrSoundboardVoiceRequired
	}
	botVoice, err := s.session.State.VoiceState(guildID, s.session.State.User.ID)
	if err != nil || botVoice == nil || botVoice.ChannelID == "" || botVoice.ChannelID != userVoice.ChannelID {
		return commands.ErrSoundboardVoiceRequired
	}
	channel, err := s.session.State.Channel(botVoice.ChannelID)
	if err != nil || channel == nil || channel.GuildID != guildID || channel.Type != discordgo.ChannelTypeGuildVoice {
		return commands.ErrSoundboardVoiceRequired
	}
	if userVoice.Deaf || userVoice.Mute || userVoice.SelfDeaf || userVoice.SelfMute || userVoice.Suppress ||
		botVoice.Deaf || botVoice.Mute || botVoice.SelfDeaf || botVoice.SelfMute || botVoice.Suppress {
		return commands.ErrSoundboardUnavailable
	}
	userPermissions, err := s.session.State.UserChannelPermissions(userID, channel.ID)
	if err != nil || !hasDiscordPermission(userPermissions, discordgo.PermissionUseSoundboard) {
		return commands.ErrSoundboardUnavailable
	}
	botPermissions, err := s.session.State.UserChannelPermissions(s.session.State.User.ID, channel.ID)
	if err != nil || !hasDiscordPermission(botPermissions, discordgo.PermissionUseSoundboard) || !hasDiscordPermission(botPermissions, discordgo.PermissionVoiceSpeak) {
		return commands.ErrSoundboardUnavailable
	}
	sounds, err := s.Sounds(ctx, guildID)
	if err != nil {
		return commands.ErrSoundboardUnavailable
	}
	available := false
	for _, sound := range sounds {
		if sound.ID == soundID {
			available = true
			break
		}
	}
	if !available {
		return commands.ErrSoundboardSoundMissing
	}
	endpoint := discordSoundboardAPI + "channels/" + url.PathEscape(channel.ID) + "/send-soundboard-sound"
	_, err = s.session.RequestWithBucketID("POST", endpoint, struct {
		SoundID string `json:"sound_id"`
	}{SoundID: soundID}, "send-soundboard-sound:"+channel.ID, discordgo.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("send Discord soundboard sound: %w", err)
	}
	return nil
}

func hasDiscordPermission(permissions, required int64) bool {
	return permissions&required != 0 || permissions&discordgo.PermissionAdministrator != 0
}

func validDiscordSound(soundID, name string) bool {
	return isDiscordSoundID(soundID) && strings.TrimSpace(name) != "" && utf8.ValidString(name) && len([]rune(name)) <= 32
}

func isDiscordSoundID(value string) bool {
	if len(value) == 0 || len(value) > 20 {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func isDiscordSnowflake(value string) bool {
	if len(value) < 17 || len(value) > 20 {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
