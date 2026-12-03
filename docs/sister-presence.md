# Sister presence rotation

Neko-Tori uses one cancellable worker, started once by `Bot.Run`. It waits for
Discord Gateway READY, reapplies after RESUMED, and exits with the bot context.
It uses DiscordGo's custom activity (`type: 4`, `name: "Custom Status"`, and
the display text in `state`) so the text is shown without a “Playing” prefix.
A single worker owns all status writes; a failed write is retried with
bounded backoff and the newest desired status wins. Updates are spaced at least
20 seconds apart, including READY/RESUMED reapplication. A desired status gets
at most five send attempts, with 1/2/4/8-second retry delays; a newer status or
Gateway reapplication starts a new bounded attempt sequence.

The common catalog is versioned as `sister-presence-v1` and pinned by the same
FNV-1a digest in both projects. It contains 160 solo entries (20 per bot for
standard, 10 per bot for each seasonal/event category) and 40 matching pairs
(10 standard and 5 for each season/event category). Pair IDs, catalog order,
and weighting are stable. Both bots hash the same Unix-epoch 120-second window
to choose whether the window is a matching pair and, if so, which pair.

## Shared protocol and catalog updates

Window ID is `floor((UnixSeconds - settleSeconds) / 120)`, including for times
before the Unix epoch. Hashes are unsigned 64-bit FNV-1a over the exact UTF-8
bytes of the seed, with offset basis `14695981039346656037`, prime
`1099511628211`, and modulo-2^64 multiplication. Window IDs use canonical base
10 with no leading zeroes; seeds are exactly `decision|<window>`,
`pair|<window>`, `solo|<role>|<window>`, and `music|<window>`. Active pool order
is standard, spring, summer, autumn, winter, christmas, new-year; within each
pool, rows retain TSV order. Music guild IDs sort by bytewise UTF-8 order.

Go and C++ tests share these fixed vectors: `decision|17000000` →
`ad1e2a83456b4831`; UTF-8 `猫🌸` → `f0087df0e8d143e2`; `music|0` →
`22341f13d514e2f8`; at Unix 124/125 with a five-second settle, window 0/1;
Unix 1705320030 selects window 14211000 and pair `standard-angel-01`; music window 0
over sorted guilds 10, 20, 30 selects guild 10. Clocks at Unix 122 and 128
produce different IDs, documenting the possible mismatch at a boundary.

The digest covers every parsed field in source row order, UTF-8 encoded, with a
NUL byte after each field. To update the catalog, edit one copy, copy its exact
bytes to the other repository, run `python tools/presence_digest.py` with both
catalog paths, update both pinned constants and the shared vectors if needed,
then run both test suites. A digest mismatch disables the shared rotation and
leaves the bot's normal online state; it never falls back to an unverified
catalog. Never edit one catalog independently.

## Calendar and configuration

Copy the same non-secret values into both runtime environments:

```dotenv
SISTER_PRESENCE_TIME_ZONE=Europe/Berlin
SISTER_PRESENCE_ROTATION_SECONDS=120
SISTER_PRESENCE_CLOCK_TOLERANCE_SECONDS=5
SISTER_PRESENCE_SPRING=03-01/06-01
SISTER_PRESENCE_SUMMER=06-01/09-01
SISTER_PRESENCE_AUTUMN=09-01/12-01
SISTER_PRESENCE_WINTER=12-01/03-01
SISTER_PRESENCE_CHRISTMAS=12-24/12-27
SISTER_PRESENCE_NEW_YEAR=12-30/01-02
```

Calendar ranges use `MM-DD/MM-DD`, with an inclusive start and exclusive end.
Winter and New Year span the year boundary. Christmas is active December
24–26; New Year is active December 30–31 and January 1. Standard text is always
included; seasonal and special-event pools are added together. The five-second
default settle tolerance delays a boundary slightly to reduce transient
disagreements, but cannot correct arbitrary machine clock skew. The worker
re-reads wall time while polling, so it recomputes after clock adjustments and
Gateway reconnects. A skew that straddles the delayed edge can still yield
different window IDs.

There is no peer network, database, or controller synchronization service.
Matching is deterministic only when both bots have the same catalog digest,
calendar configuration, time-zone data, and computed window ID. Discord does
not guarantee millisecond-simultaneous display; a clock or config mismatch can
temporarily show different choices. Either bot continues its own local
rotation if the other is offline.

## Music

When an existing Lavalink session is actively playing, the worker takes a
sorted snapshot of current unpaused guild tracks under the music lock, releases
the lock, then chooses a guild deterministically by window. The displayed form
is `Title – Artist | sister comment`; the sisters may have different songs but
share the same matching comment. No track is invented when playback is idle.
A song change is coalesced to the newest state and respects Discord's 20-second
minimum update spacing. Text is sanitized and capped at 128 Unicode code points.

Neko-Tori keeps `NEKOTORI_PRESENCE_ACTIVITIES` and its optional read-only
`NEKOTORI_PRESENCE_GUILD_ID` calendar lookup as additional local solo choices.
They do not change the shared pair choice. Music and calendar reads run on the
presence worker, not a Gateway callback. DPP/DiscordGo receive only the final
text and activity type.
The legacy NEKOTORI_PRESENCE_INTERVAL setting remains accepted for compatibility; the synchronized worker uses SISTER_PRESENCE_ROTATION_SECONDS (120 seconds by default).

## Verification

Run Neko-Tori tests with `go test ./...`; ARM64 compile-only validation uses
`GOOS=linux GOARCH=arm64 go build ./cmd/nekotori`. Tests use the embedded
catalog and in-memory music snapshots. They do not connect to Discord or
Lavalink. Production timing, Discord rendering, and cross-process clock
alignment still require a later controlled live verification.
