# Discord Soundboard

Neko-Tori exposes Discord's native guild soundboard through `/soundboard`.
It does not download, host, or accept arbitrary audio URLs.

## Commands

- `/soundboard list` lists up to 25 available sounds from Discord's default
  soundboard and the current guild. Prefix forms are `nya!soundboard list` and
  `@NekoTori soundboard list`.
- `/soundboard play sound_id:<id>` plays a sound ID shown by `list`. The
  prefix and mention forms are `nya!soundboard play <id>` and
  `@NekoTori soundboard play <id>`.

Responses are private for slash interactions. Playback requires the member and
Neko-Tori to be in the same regular voice channel. Both must have the effective
`USE_SOUNDBOARD` permission there; the bot also needs `SPEAK` and must not be
muted or deafened. Stage channels, cross-guild sounds, and arbitrary external
sounds are not supported.

The implementation calls Discord's documented [Soundboard REST API](https://github.com/discord/discord-api-docs/blob/main/developers/resources/soundboard.mdx)
using API v10 explicitly. This is scoped to these endpoints because the
repository's vendored DiscordGo version defaults other REST and Gateway traffic
to v9. Sound IDs are numeric and bounded; Discord's built-in default IDs may be
short values such as `1`, while guild IDs are snowflakes. The chosen sound is
checked against the current default and guild sound lists again immediately
before playback. The requesting member and bot must be connected and neither
may be deafened, muted, or suppressed; the member must be allowed to use the
soundboard, and the bot needs `USE_SOUNDBOARD` and `SPEAK`. Discord
authorization and channel policy remain authoritative; API failures return a
generic user-facing error without exposing response details.

No live Discord call is made by unit tests. The adapter tests use an in-memory
HTTP transport and synthetic guild, member, permission, and voice-state data.
