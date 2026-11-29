# Neko-Tori

[![Go CI](https://github.com/Reina-Kousaka1/Neko-Tori/actions/workflows/ci.yml/badge.svg?branch=Neko)](https://github.com/Reina-Kousaka1/Neko-Tori/actions/workflows/ci.yml?query=branch%3ANeko)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue)
![Platforms](https://img.shields.io/badge/Builds-Windows%20%7C%20Linux%20AMD64%20%7C%20ARM64-blue)

An elegant Go Discord bot intended to become the successor to the archived
Java bot. It is designed to use NekoDB for persistent application data and
DisGoLink with Lavalink v4 for music, while keeping Discord actions in the bot.

## Current status

This repository contains strict runtime configuration, a vendored and pinned
NekoDB protocol client, a TLS 1.3/mTLS data adapter, a shared command registry,
and a DiscordGo Gateway runtime. `/ping`, `/db-health`, `/daily`, `/weekly`,
`/work`, `/profile`, `/balance`, `/pay`, `/shop`, `/buy`, and `/inventory` are available
as slash commands and through `nya!` or a direct bot mention. Royal Ribbons
commands invoke versioned NekoDB definitions.
local mTLS tests exercise rewards, balances, wallet transfers, paginated catalog
reads, purchases, inventory reads, and idempotent message XP against NekoDB's server library
with synthetic certificates and data.
Slash replies for economy commands are private to the
invoking user. Prefix and mention replies appear in the channel where they are
invoked.

Tori's rule-based Discord presence rotates after the Gateway is ready. The
default interval is 120 seconds; `NEKOTORI_PRESENCE_INTERVAL` and
`NEKOTORI_PRESENCE_ACTIVITIES` can configure a bounded list of playing,
watching, and listening activities. See `docs/architecture.md` for the format.

Still not implemented: refunds, Lavalink music playback, Discord moderation
actions and permission checks, and modmail. Durable guild-scoped moderation
case recording is available through the NekoDB adapter, but no action commands
invoke it yet. No live Discord token or
production database has been used.

## Development

Requires Go 1.27 or newer.

```sh
go test ./...
go test -race ./...
go vet ./...
go build ./...
```

The test configuration uses generated test certificates and synthetic
credentials. Do not add real Discord or database secrets to `.env.example` or
Git. Prefix commands require the Discord Message Content privileged intent to
be enabled for the bot application. Slash commands already registered for the
application can be handled immediately; Neko-Tori only creates or edits its
two commands when `NEKOTORI_REGISTER_SLASH_COMMANDS=true` is explicitly set.
Music is not implemented; Lavalink compatibility remains unverified.

## Local Docker stack

`compose.yaml` describes a local Neko-Tori plus NekoDB stack. It publishes no
ports, uses a private database-only network plus a separate outbound network
for Discord, persists NekoDB in a named volume, and sets both restart policies
to `no`. Copy `.env.docker.example` to `.env` and supply only synthetic local
credentials and certificates before validating it. Discord and database
secrets are mounted as files at runtime. The database healthcheck uses a
separate read-only mTLS identity. The bot healthcheck reports process
liveness and Discord Gateway readiness through a loopback-only endpoint; it
does not claim that a live database query is healthy.

The Compose file expects this repository and NekoDB in sibling directories.
Docker is unavailable in the current environment, so neither Compose parsing,
image builds nor container startup have been verified locally. CI performs
multi-architecture image builds without publishing images.

## Integration status

See [`docs/nekodb-contract-v1.md`](docs/nekodb-contract-v1.md) for the
protocol, identity, permission, and local integration-test details. The
NekoDB client, protocol, economy, command, and server sources are vendored from
NekoDB commit `ba8dad46a6b2bdbab6183a70ce0d1c43b33a0fa2` so this repository
builds without a local sibling checkout. Keep the vendor snapshot aligned when
updating the NekoDB protocol dependency. DiscordGo v0.29.0 and its dependencies are pinned
and vendored as well.

## License

GPL-3.0. See [`LICENSE`](LICENSE).
