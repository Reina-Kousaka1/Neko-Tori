# Moderation authorization foundation

`internal/moderation.Authorize` is a fail-closed policy evaluator for future
moderation handlers. It checks the actor's required guild permission, checks
the bot's permission for Discord-side moderation actions, protects the guild
owner, rejects self-actions, and requires a strictly higher role position for
the actor and bot when the action targets a current member. Unban checks Ban
Members permission without requiring the banned user to be a current member.
Warn uses Manage Messages as the moderator capability but does not require a
guild permission from the bot. Purge requires Manage Messages for both the
moderator and bot and targets a verified guild text or announcement channel;
the effective permissions include Discord's @everyone, combined-role, and
member channel overwrites. Member role hierarchy is not used for channel
cleanup.

The evaluator accepts snapshots; it does not fetch or authenticate them. A
handler must fetch the guild owner, role list, actor, target, and bot member
from Discord for the same guild, use bounded request contexts, and deny the
action if any lookup fails or returns mismatched identities. Stale gateway
cache data is not suitable for this authorization decision. Position ties are
denied deliberately.

The shared slash, `nya!` prefix, and bot-mention command registry exposes
warn, timeout, kick, ban, unban, and a purge limited to 100 recent messages
through a coordinator backed by NekoDB's
durable intent lifecycle. It fetches fresh Discord REST role/member data before
reserving a case and again before making one action request. A repeated
interaction cannot repeat the action. If Discord's response is uncertain, or
the final NekoDB write cannot be confirmed, the case remains unresolved until
an authorized moderator reviews it.

When the configured NekoDB principal grants `moderation-history`, the private
`/cases` slash command displays at most eight recent cases from the current
guild. Prefix and mention invocations do not return case data because their
responses are public. The bot fetches the guild, member, and roles
through bounded Discord REST requests for each invocation and allows only the
guild owner or members with Administrator, Manage Messages, or Manage Guild.
Purge cases store the channel ID and requested limit; NekoDB independently enforces the explicit operation grant and denies
read-only/controller roles. Responses are ephemeral for slash commands;
reasons are length-bounded and neutralized before display. Missing grants or
failed permission lookups fail closed.

When the NekoDB principal also grants `command-execute`, the private
`/case-resolve` command can append one evidence note and an observed
`succeeded` or `failed` outcome to a pending or unknown case. It requires a
fresh permission check using the same moderator policy as `/cases`; public
prefix and mention invocations are rejected. This is an append-only human
review: the case's original pending/unknown status remains unchanged, NekoDB
does not independently verify the evidence, and no Discord action is issued
or retried. The command's invocation ID provides idempotent replay, so retrying
the same review does not create a second one. Conflicting or subsequent
reviews are rejected by NekoDB. Case history displays the original status and
the separate review metadata privately.

When the principal also grants `moderation-history`, the private
`/case-reconcile` command can verify an unresolved timeout, kick, ban, or unban
against Discord's audit log. It requires the same fresh moderator permission
check as `/cases`, plus the bot's current View Audit Log permission (or
Administrator). Reconciliation requires exactly one entry matching the guild,
case number in the exact audit reason, expected action type, target, and bot
executor; timeouts must also contain a valid timeout-change record. A missing,
ambiguous, unsupported, or inaccessible audit record leaves the case unchanged
and is never interpreted as proof that an action failed. Warnings and purges
are not reconciled because their current delivery paths do not produce a
reliable matching audit record. On a unique match, NekoDB appends a `succeeded`
review with the Discord audit entry ID; the original case status remains
unchanged and no Discord action is issued or retried. The exact case read is
guild-scoped and uses the existing moderation-history permission grant.

Slash responses are ephemeral. Prefix and mention responses use the bot's
existing public message behavior. No live Discord action or command
registration was performed during local verification. A deployment requires
the NekoDB application principal to be granted `command-execute` and
`moderation-history`. The bot also needs View Audit Log to reconcile supported
actions.
