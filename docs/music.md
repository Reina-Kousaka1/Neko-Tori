# Music subsystem status

## Current implementation

`internal/music` currently provides an in-memory, guild-isolated playback queue
core. It caps a guild at 50 tracks and the process at 256 active guild queues;
encoded tracks are capped at 4 KiB. Concurrent queue mutations are serialized,
and each enqueue receives a unique playback ID. Completion advances only when
the event identifies the current playback, so stale or duplicate track-end
events cannot skip the next item. Track titles have `@` neutralized before
they reach Discord-facing code, and track URLs must use HTTP(S) without user
credentials.

Queue state is process-local and is lost on restart. The Gateway requests
Discord's non-privileged `GUILD_VOICE_STATES` intent and attaches the invoking
member's cached voice channel to the shared command invocation. When an
optional Lavalink node is configured, the shared registry registers `play`,
`skip`, `stop`, `pause`, `resume`, `queue`, `nowplaying`, `leave`, `volume`,
`shuffle`, `repeat`, `seek`, `remove`, `move`, and `clear`. The service
serializes playback operations per guild, requires the requester to be in the
bot's voice channel for playback controls, and passes a fresh playback ID
through Lavalink track user data on every start. This ignores stale or
duplicate end events, including when a repeat mode replays the current track.
The commands are absent when Lavalink is not configured.

`repeat` accepts `off`, `all`, or `one`. `shuffle` changes only upcoming tracks.
`remove` and `move` use one-based positions in the upcoming queue; position 1
does not refer to the currently playing track. `clear` empties upcoming tracks
but lets the current track finish. `seek` accepts whole seconds, `m:ss`, or
`h:mm:ss`, and rejects positions at or beyond a known finite track duration.
The same commands and validation pass through slash, `nya!`, and direct bot
mention dispatch. Queue state remains process-local and is intentionally not
restored after restart or player disconnect.

The DisGoLink adapter uses one independent client identity for Neko-Tori,
forwards only the bot's own voice-state updates, and accepts explicit `ws://`
or `wss://` node URLs. It performs at most three bounded startup attempts;
DisGoLink then reconnects an established node with exponential backoff capped
at 60 seconds. Lavalink password configuration accepts either an environment
value or an absolute password-file path, never both. Keep file-based secrets
outside Git and image layers.

### Spotify search

Use `nya!play spotify: artist and track` (or the equivalent `/play` query) to
request a Spotify catalog search. Ordinary text searches continue to use
YouTube search. The bot translates the explicit `spotify:` selector to
Lavalink's `spsearch:` identifier; it does not call Spotify directly and does
not store Spotify credentials.

Spotify search therefore requires the Lavalink v4 node to have a compatible
LavaSrc plugin installed and configured with its own Spotify client ID and
client secret. Those credentials belong only on the Lavalink host, never in
Neko-Tori's `.env`, Docker image, or Discord messages. LavaSrc resolves Spotify
metadata and mirrors the result to a configured playable source; Spotify itself
does not provide the audio stream through this adapter. If the plugin or its
playable source is unavailable, the command reports that the track could not be
found. LavaSrc documents direct Spotify track, album, playlist, and artist
URLs. Neko-Tori forwards these HTTP(S) links unchanged. Track links resolve to
one track; playlist-shaped results are queued in order, with at most 50 tracks
accepted per command. If the whole result does not fit the remaining guild
queue, the import is rejected atomically. A synthetic local protocol test
covers Spotify search, a direct track URL, an ordered playlist, and the 50-track
cap. Direct links are accepted only over HTTPS from YouTube's supported hosts
or `open.spotify.com`; arbitrary URLs, IP addresses, credentials, and custom
ports are rejected before reaching Lavalink. This keeps Discord users from
using the node's URL loader to request unrelated internal or external hosts.
Lavalink load responses are also limited to 1 MiB before decoding. The
node still controls how many playlist entries it returns; configure LavaSrc's
`playlistLoadLimit` to 50 or less to limit its work at the source. This does
not verify the installed node's plugin configuration or live playback. No real
Spotify account, Lavalink node, or live playback has been tested. See the
[LavaSrc supported URL
documentation](https://github.com/topi314/LavaSrc#supported-urls-and-queries).

For the local Compose stack, add the variables from `.env.music.example` to
the untracked `.env`, create the referenced password file, then include
`compose.music.yaml` with `compose.yaml`. The overlay supplies the password as
a file-backed Docker secret. Omit the overlay to leave music disabled. Its
example hostname is non-routable and is not a service endpoint.

## Lavalink client review

The official [DisGoLink v4 project](https://github.com/disgoorg/disgolink)
documents Lavalink 4 support and examples for DiscordGo's
`ChannelVoiceJoinManual` plus voice-state/server event forwarding. Its current
module version is an untagged pseudo-version
`v4.0.0-20260901174616-89f7a7fecb6e`, with `go 1.25.0`; the local toolchain is
Go 1.27.1. This is compatible at the declared Go-version level, but remains an
untagged dependency. The module source confirms that track user data is
supported, which carries the queue playback ID for duplicate-event
protection. The dependency is pinned to the reviewed pseudo-version
`v4.0.0-20260901174616-89f7a7fecb6e` and vendored. No production or configured
Lavalink node has been contacted; adapter tests use synthetic inputs and
service-level fakes. Live playback remains unverified.

The local synthetic Lavalink protocol test verifies the node handshake,
track loading, both Discord voice events reaching the v4 player REST endpoint,
track-end queue advancement, and one player update per expected transition.
The synthetic reconnect test forces a WebSocket disconnect and confirms that
DisGoLink offers the previous `Session-Id` and becomes available again after
the mock server accepts the resumed session. The vendored DisGoLink node has a
small lifecycle patch: explicit `Close` cancels its reconnect context, while an
unexpected socket loss still retries with exponential backoff. A synthetic
race test closes the backend during the pending retry and verifies that no new
connection is made. This tests local shutdown behavior only; playback against a
real Lavalink node remains unverified. No production connection or playback
test has been run.

## Discord voice compatibility and DAVE

Neko-Tori uses DiscordGo v0.29.0 for its single Discord Gateway session. In
this Lavalink architecture, DiscordGo sends the bot's voice-state request and
forwards the resulting voice-state/server events; it does not open the media
voice connection. DisGoLink sends those events to Lavalink. DAVE encryption is
handled by the Lavalink node that joins Discord's voice gateway, so replacing
Tori's primary Gateway library is not the required DAVE migration for this
design.

The upstream Lavalink project identifies v4.2.0 as its first release with
DAVE support and requires the client to provide `channelId` in the voice
state. The pinned DisGoLink model includes `channelId`, and the local synthetic
protocol test verifies that the field is sent with the voice handshake. The
upstream Lavalink client list currently marks DisGoLink as DAVE-capable.
References: [Lavalink v4.2.0 release](https://github.com/lavalink-devs/Lavalink/releases/tag/4.2.0),
[Lavalink client compatibility](https://github.com/lavalink-devs/Lavalink/blob/master/docs/clients.md),
and [Discord's DAVE requirements](https://discord.com/developers/docs/topics/voice-connections#end-to-end-encryption-dave-protocol).

This establishes protocol-level code compatibility, not operational readiness.
The version and runtime configuration of the Lavalink node intended for
Neko-Tori have not been verified, and no live Discord/Lavalink voice session
has been run. At startup, Tori now reads the authenticated `/v4/info` response
and refuses a node older than stable Lavalink 4.2.x; this incompatibility is
not retried as a transient connection error. Before production playback,
verify that the actual node's DAVE runtime is supported on its host and that an
isolated test bot can join, play, and leave a voice channel. Keep the bot's
Lavalink credentials on the Lavalink client side as documented above. Queue
state also remains process-local and is lost on restart.
