# Gaming player lookups

Neko-Tori registers five independent slash commands: `/fortnite username`,
`/valorant username`, `/rainbow username`, `/overwatch username`, and
`/osu username`. There is no `/stats` parent command. The same registry also
accepts `nya!fortnite <username>`, `nya!valorant <username>`,
`nya!rainbow <player name> [pc|psn|xbox]`, `nya!overwatch <battletag>`,
`nya!osu <username>`, and the equivalent direct bot-mention forms. Message-
based lookups run asynchronously under the bounded command limiter and return
public embeds. Slash interactions are deferred before the provider request and
return ephemeral embeds. Player profiles and statistics are not persisted.

## Providers and availability

- **Fortnite:** uses the documented third-party Fortnite-API.com Battle Royale
  stats endpoint. Configure an API key with `NEKOTORI_FORTNITE_API_KEY` or
  `NEKOTORI_FORTNITE_API_KEY_FILE`. This is not an Epic-operated player-stats
  API. Without the key, the command responds that it is not configured.
- **osu!:** uses the official osu! API v2 public OAuth client-credentials flow.
  Configure `NEKOTORI_OSU_CLIENT_ID` and either
  `NEKOTORI_OSU_CLIENT_SECRET` or `NEKOTORI_OSU_CLIENT_SECRET_FILE`. Keep the
  secret out of Git and prefer a protected secret file in deployments. The
  access token is cached in memory until shortly before expiry; player data is
  not cached. The client does not poll automatically.
- **Overwatch 2:** uses the documented OverFast API, an unofficial service
  which exposes public Blizzard profile data. Battletags are sent with `#`
  encoded as `-`. Private profiles or provider-side outages may yield no data.
- **VALORANT:** the command is registered, but arbitrary Riot ID lookup is not
  enabled. Riot personal stats require player authorization (RSO) and
  appropriate production access; this project has no account-linking flow. The
  command explains this limitation instead of pretending to query.
- **Rainbow Six Siege:** uses the documented read-only Arenyze R6 API v2
  profile endpoint. Configure `NEKOTORI_ARENYZE_API_KEY` or
  `NEKOTORI_ARENYZE_API_KEY_FILE`. The API key is required and has a provider
  quota/expiry. `/rainbow` accepts an optional platform (`PC`, `PlayStation`,
  or `Xbox`); omitted platform defaults to PC. Arenyze is a third-party service,
  not affiliated with Ubisoft. The response includes only values actually
  returned by the profile/stats payload; a missing public profile or stats
  block is reported without substituting values.

Every HTTP client has an 8-second timeout and caps response bodies at 1 MiB.
HTTP 429 is surfaced as a friendly rate-limit response; requests are not
automatically retried, so provider cooldowns are respected. Provider errors,
missing profiles, hidden profiles, and missing configuration never produce
invented metrics. Calls use synthetic HTTP fixtures in tests; no live provider
request or Discord command registration is part of the test suite.

## References

- [Epic Fortnite Data API](https://dev.epicgames.com/documentation/fortnite/using-fortnite-data-api-in-fortnite) covers island engagement metrics, not individual player stats.
- [Fortnite-API.com Battle Royale stats endpoint](https://dash.fortnite-api.com/endpoints/stats) documents player stats and API-key requirements.
- [Riot VALORANT API documentation](https://developer.riotgames.com/docs/valorant) describes API access and RSO requirements for player-serving apps.
- [osu! API documentation](https://osu.ppy.sh/docs/index.html) documents OAuth and public user data.
- [OverFast API documentation](https://overfast-api.tekrop.fr/docs) documents public-profile stats, rate limits, and its unofficial data source.
- [Arenyze Rainbow Six API reference](https://docs.arenyze.com/r6) documents the profile endpoint, `nameOnPlatform`, platform types and `api-key` authentication. Its [limits documentation](https://docs.arenyze.com/limits) describes shared quota and per-minute limits.
