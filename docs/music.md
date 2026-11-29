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

Queue state is process-local and is lost on restart. The queue manager does not
join voice channels, contact Lavalink, load tracks, or register commands yet.
Music is not an operational bot feature at this stage.

## Lavalink client review

The official [DisGoLink v4 project](https://github.com/disgoorg/disgolink)
documents Lavalink 4 support and examples for DiscordGo's
`ChannelVoiceJoinManual` plus voice-state/server event forwarding. Its current
module version is an untagged pseudo-version
`v4.0.0-20260901174616-89f7a7fecb6e`, with `go 1.25.0`; the local toolchain is
Go 1.27.1. This is compatible at the declared Go-version level, but remains an
untagged dependency. The module source confirms that track user data is
supported, which can carry the queue playback ID for duplicate-event
protection. No dependency was added and no Lavalink connection was attempted
in this queue-only step.

Before live integration, the adapter still needs mockable node lifecycle and
REST boundaries, bounded connect/reconnect behavior, Discord voice handshake
tests, queue-to-player transition tests, permission and same-voice-channel
checks, and cleanup on shutdown. Live playback has not been verified.
