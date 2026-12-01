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
hours. Relationship state is a separate, optional NekoDB command described
below; this interaction command does not create or query relationships.

## Relationship commands

When NekoDB has the `social.relationship.v1` command provisioned, Tori exposes
`/marry propose user:<member>`, `/marry accept`, `/marry decline`,
`/marry cancel`, `/marriage`, and `/divorce`. The same handlers support
`nya!marry propose @member`, `nya!marry accept`, `nya!marry decline`,
`nya!marry cancel`, `nya!marriage`, and `nya!divorce`, as well as direct bot
mentions.

A proposal remains pending until its recipient accepts it. Only that recipient
can accept or decline; only the proposer can cancel; either participant can
end an accepted relationship. Both members can have at most one active
relationship per server. Tori checks that a proposed recipient is currently a
non-bot member of the server and fails closed if Discord membership cannot be
verified. Status responses are private for slash commands and use plain user
IDs in non-ephemeral contexts to avoid unsolicited mentions.

NekoDB writes the relationship state and both member references atomically.
Discord invocation IDs become durable idempotency keys, so a replay cannot
repeat a transition. A changed action under the same key is rejected. Ended
relationship state is removed; the system does not provide a searchable
relationship history or affect Royal Ribbons.

Provision an enabled command definition separately from the existing `social`
definition:

```json
{
  "name": "relationship",
  "version": 1,
  "kind": "social.relationship.v1",
  "enabled": true
}
```

The Tori runtime needs only its existing `command-execute` grant for its own
namespace. A trusted NekoDB operator must provision the definition; Tori does
not register commands or broaden its certificate permissions.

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
