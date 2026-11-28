# Neko-Tori

An elegant Go Discord bot intended to become the successor to the archived
Java bot. It is designed to use NekoDB for persistent application data and
DisGoLink with Lavalink v4 for music, while keeping Discord actions in the bot.

## Current status

This repository currently contains its original GPL-3.0 license and this
initial Go foundation: CI, strict TLS-oriented configuration validation, and a
draft NekoDB integration boundary. There is no Discord gateway, command router,
NekoDB client, Lavalink connection, music playback, moderation, or modmail yet.
Those features are planned, not implemented.

## Development

Requires Go 1.27 or newer.

```sh
go test ./...
go test -race ./...
go vet ./...
go build ./...
```

The test configuration uses synthetic credentials. Do not add real Discord or
database secrets to `.env.example` or Git. The eventual runtime is intended to
use DiscordGo and DisGoLink; voice compatibility must be validated before
claiming music support.

## Integration status

See [`docs/nekodb-contract-v1.md`](docs/nekodb-contract-v1.md). NekoDB has a
development protocol v1, TLS 1.3/mTLS server, and Go client, but Neko-Tori does
not yet import the client or establish a database connection.

## License

GPL-3.0. See [`LICENSE`](LICENSE).
