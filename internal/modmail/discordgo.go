package modmail

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/bwmarrin/discordgo"
)

var errPrivateChannelRequired = errors.New("modmail destination must be a private guild text channel")

type DiscordGoTransport struct {
	session *discordgo.Session
}

func NewDiscordGoTransport(session *discordgo.Session) (*DiscordGoTransport, error) {
	if session == nil {
		return nil, errors.New("Discord session is required")
	}
	return &DiscordGoTransport{session: session}, nil
}

func (t *DiscordGoTransport) ValidateDestination(ctx context.Context, guildID, channelID string) error {
	if t == nil || t.session == nil || ctx == nil || !decimalID(guildID) || !decimalID(channelID) {
		return errPrivateChannelRequired
	}
	channel, err := t.session.Channel(channelID, discordgo.WithContext(ctx))
	if err != nil || channel == nil || channel.GuildID != guildID || channel.Type != discordgo.ChannelTypeGuildText {
		return errPrivateChannelRequired
	}
	roles, err := t.session.GuildRoles(guildID, discordgo.WithContext(ctx))
	if err != nil {
		return errPrivateChannelRequired
	}
	var everyone *discordgo.Role
	for _, role := range roles {
		if role != nil && role.ID == guildID {
			everyone = role
			break
		}
	}
	if everyone == nil || everyone.Permissions&discordgo.PermissionAdministrator != 0 {
		return errPrivateChannelRequired
	}
	everyonePermissions := everyone.Permissions
	for _, overwrite := range channel.PermissionOverwrites {
		if overwrite.Type == discordgo.PermissionOverwriteTypeRole && overwrite.ID == guildID {
			everyonePermissions &^= overwrite.Deny
			everyonePermissions |= overwrite.Allow
			break
		}
	}
	if everyonePermissions&discordgo.PermissionViewChannel != 0 {
		return errPrivateChannelRequired
	}
	if t.session.State == nil || t.session.State.User == nil {
		return errPrivateChannelRequired
	}
	permissions, err := t.session.UserChannelPermissions(t.session.State.User.ID, channelID)
	needed := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks)
	if err != nil || permissions&needed != needed {
		return errPrivateChannelRequired
	}
	return nil
}

func (t *DiscordGoTransport) IsGuildMember(ctx context.Context, guildID, userID string) bool {
	if t == nil || t.session == nil || ctx == nil || !decimalID(guildID) || !decimalID(userID) {
		return false
	}
	member, err := t.session.GuildMember(guildID, userID, discordgo.WithContext(ctx))
	return err == nil && member != nil && member.User != nil && member.User.ID == userID
}

func (t *DiscordGoTransport) Forward(ctx context.Context, channelID string, message ForwardedMessage) (string, error) {
	if t == nil || t.session == nil || ctx == nil || !decimalID(channelID) || !decimalID(message.UserID) ||
		!decimalID(message.MessageID) || len(message.Content) > maxContentBytes {
		return "", ErrInvalidRequest
	}
	description := message.Content
	if description == "" {
		description = "(No text; see the attached files below.)"
	}
	description = strings.ReplaceAll(description, "@", "@\u200b")
	embed := &discordgo.MessageEmbed{Title: "New Modmail Message", Description: description,
		Color: 0xE8BD58, Timestamp: message.Timestamp.Format("2006-01-02T15:04:05Z07:00"),
		Fields: []*discordgo.MessageEmbedField{
			{Name: "From", Value: message.Username, Inline: true},
			{Name: "User ID", Value: "`" + message.UserID + "`", Inline: true},
			{Name: "Source message", Value: "`" + message.MessageID + "`", Inline: true},
		}}
	if err := appendAttachmentFields(embed, message.Attachments); err != nil {
		return "", err
	}
	created, err := t.session.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Embeds:          []*discordgo.MessageEmbed{embed},
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: []string{}, Roles: []string{}},
	}, discordgo.WithContext(ctx))
	if err != nil || created == nil || !decimalID(created.ID) {
		return "", ErrUnavailable
	}
	return created.ID, nil
}

func appendAttachmentFields(embed *discordgo.MessageEmbed, attachments []Attachment) error {
	if len(attachments) == 0 {
		return nil
	}
	var fields []string
	for _, attachment := range attachments {
		if !safeDiscordAttachmentURL(attachment.URL) || len(attachment.Name) > 255 {
			return ErrInvalidRequest
		}
		name := strings.NewReplacer("[", "(", "]", ")", "`", "ˋ", "@", "@\u200b", "\\", "\\\\", "(", "\\(", ")", "\\)").Replace(attachment.Name)
		name = strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == 0 {
				return ' '
			}
			return r
		}, name)
		fields = append(fields, fmt.Sprintf("[%s](<%s>)", name, attachment.URL))
	}
	chunk := ""
	flush := func() {
		if chunk != "" {
			embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{Name: "Attachments", Value: chunk})
			chunk = ""
		}
	}
	for _, field := range fields {
		candidate := field
		if chunk != "" {
			candidate = chunk + "\n" + field
		}
		if len(candidate) > 1024 {
			flush()
			candidate = field
		}
		if len(candidate) > 1024 {
			return ErrInvalidRequest
		}
		chunk = candidate
	}
	flush()
	if len(embed.Fields) > 25 {
		return ErrInvalidRequest
	}
	return nil
}

func safeDiscordAttachmentURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.User == nil &&
		(parsed.Hostname() == "cdn.discordapp.com" || parsed.Hostname() == "media.discordapp.net") &&
		parsed.Port() == "" && strings.HasPrefix(parsed.Path, "/attachments/")
}

func (t *DiscordGoTransport) Confirm(ctx context.Context, userID, content string) error {
	if t == nil || t.session == nil || ctx == nil || !decimalID(userID) || len(content) == 0 || len(content) > 500 {
		return ErrInvalidRequest
	}
	channel, err := t.session.UserChannelCreate(userID, discordgo.WithContext(ctx))
	if err != nil || channel == nil || !decimalID(channel.ID) {
		return ErrUnavailable
	}
	_, err = t.session.ChannelMessageSend(channel.ID, content, discordgo.WithContext(ctx))
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func (t *DiscordGoTransport) Reply(ctx context.Context, userID, content string) (string, error) {
	if t == nil || t.session == nil || ctx == nil || !decimalID(userID) || strings.TrimSpace(content) == "" || len(content) > 1800 {
		return "", ErrInvalidRequest
	}
	channel, err := t.session.UserChannelCreate(userID, discordgo.WithContext(ctx))
	if err != nil || channel == nil || !decimalID(channel.ID) {
		return "", ErrUnavailable
	}
	message, err := t.session.ChannelMessageSendComplex(channel.ID, &discordgo.MessageSend{
		Content:         "A member of the moderation team replied to your Modmail:\n" + content,
		AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}, Users: []string{}, Roles: []string{}},
	}, discordgo.WithContext(ctx))
	if err != nil || message == nil || !decimalID(message.ID) {
		return "", ErrUnavailable
	}
	return message.ID, nil
}
