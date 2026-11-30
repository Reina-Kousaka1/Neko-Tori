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
cap. Lavalink load responses are also limited to 1 MiB before decoding. The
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

## Discord voice compatibility blocker

The current Gateway dependency is upstream `github.com/bwmarrin/discordgo`
at v0.29.0. It does not implement Discord's DAVE end-to-end voice encryption.
Discord's current voice requirements make DAVE mandatory for ordinary voice
calls; a Lavalink handshake and synthetic voice-state forwarding test do not
prove that a real Discord voice session can join or play audio. Therefore the
music commands and Lavalink adapter are implemented, but regular voice playback
is **not production-ready** and must not be reported as operational.

There is a viable upstream Go direction: DisGo v0.19.0 added DAVE support via
`godave`, but its release also documents breaking API changes. Replacing
DiscordGo would touch this bot's Gateway, REST, cache, command interaction and
voice adapters, so it requires a dedicated migration with regression coverage;
it is not a dependency-only swap. The reviewed `cartridge-gg/discordgo` fork is
closer to the current API and adds a native `libdave` binding, but requires a
C++/vcpkg toolchain and a git submodule. Its Windows and Linux ARM64 support
has not been verified for this project. Neither option has been adopted yet.

Next safe step: compare a DisGo migration against the DiscordGo fork in a
dedicated working copy based on the existing branch, without creating another
branch unless authorized. Verify reproducible builds on supported targets and
test voice handshakes with an isolated Discord application and Lavalink node.
Do not treat synthetic Lavalink protocol tests as proof of DAVE voice
compatibility. Discord's [DAVE rollout announcement](https://discord.com/blog/bringing-dave-to-all-discord-platforms)
states that clients without DAVE support can no longer join calls as of March
1, 2026, and the [DisGo v0.19.0 release](https://github.com/disgoorg/disgo/releases/tag/v0.19.0)
documents its DAVE support. This documentation records a code and contract
review; it does not claim a live connection or playback test.
