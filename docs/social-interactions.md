# Consent-based social interactions

Neko-Tori exposes `/social consent`, `/social hug`, `/social boop`,
`/social compliment`, and `/social highfive`. The same command registry is used
by `nya!social ...` and direct bot mentions. Slash responses are ephemeral;
prefix and mention responses contain only generic outcome text and do not
mention either member.

## Consent and processing

Participation is disabled until each member opts in separately in each Discord
server with `/social consent setting:on` or `nya!social consent on`. Use `off`
to withdraw consent for future interactions. Previous aggregate interaction
receipts remain in NekoDB's bounded, encrypted storage and are not queryable
through a bot command.

A repeated old consent request reports the current stored preference and never
reapplies its original opt-in or opt-out. NekoDB keeps consent idempotency
receipts permanent because expiring them without a protocol-level stale-request
rejection guarantee could allow a delayed opt-in to undo a later opt-out.

Before writing an interaction, Tori verifies through Discord that the recipient
is currently a member of the invoking server. It rejects self-interactions and
fails closed if that verification is unavailable. NekoDB then checks both
members' consent, the configured actor cooldown, guild scope and idempotency in
one storage transaction. The command does not store message text. Replaying the
same Discord invocation ID is idempotent; a new action remains subject to the
database cooldown.

Supported actions are `hug`, `boop`, `compliment`, and `highfive`. The default
NekoDB safety cooldown is not embedded in Tori: it is configured in the
versioned NekoDB command definition and must be between one second and 24
hours. Relationship, marriage, free-form messages, and searchable social
history are not part of this feature.

## NekoDB provisioning

A trusted NekoDB operator must register an enabled application/namespace-scoped
command definition before using the feature:

```json
{
  "name": "social",
  "version": 1,
  "kind": "social.interaction.v1",
  "enabled": true,
  "social_cooldown_ms": 60000
}
```

Choose a cooldown appropriate for the server's policy. Register it using the
existing administrative `command-register` flow and explicitly target the
Neko-Tori application. Do not grant `command-register` to Tori's runtime
certificate. The runtime principal needs only the existing `command-execute`
grant for its own namespace. The definition is stored by NekoDB, not in
application configuration.

## Verification limits

Unit and local mTLS integration tests exercise consent, cooldown, replay,
guild isolation, and the actual NekoDB command contract with synthetic data.
They do not perform live Discord calls, register a production slash command,
or prove an operator's NekoDB principal configuration.
