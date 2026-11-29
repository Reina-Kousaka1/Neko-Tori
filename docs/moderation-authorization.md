# Moderation authorization foundation

`internal/moderation.Authorize` is a fail-closed policy evaluator for future
moderation handlers. It checks the actor's required guild permission, checks
the bot's permission for Discord-side moderation actions, protects the guild
owner, rejects self-actions, and requires a strictly higher role position for
the actor and bot when the action targets a current member. Unban checks Ban
Members permission without requiring the banned user to be a current member.
Warn uses Manage Messages as the moderator capability but does not require a
guild permission from the bot.

The evaluator accepts snapshots; it does not fetch or authenticate them. A
handler must fetch the guild owner, role list, actor, target, and bot member
from Discord for the same guild, use bounded request contexts, and deny the
action if any lookup fails or returns mismatched identities. Stale gateway
cache data is not suitable for this authorization decision. Position ties are
denied deliberately.

The shared slash, `nya!` prefix, and bot-mention command registry exposes
warn, timeout, kick, ban, and unban through a coordinator backed by NekoDB's
durable intent lifecycle. It fetches fresh Discord REST role/member data before
reserving a case and again before making one action request. A repeated
interaction cannot repeat the action. If Discord's response is uncertain, or
the final NekoDB write cannot be confirmed, the case remains unresolved and
must be reviewed; there is no automatic reconciliation command yet.

Slash responses are ephemeral. Prefix and mention responses use the bot's
existing public message behavior. No live Discord action or command
registration was performed during local verification. A deployment requires
the NekoDB application principal to be granted `moderation-case` and the bot
to have the Discord permissions required for the selected action.
