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

This policy is not yet wired to a Discord moderation command. Neko-Tori does
not currently issue warn, timeout, kick, ban, or unban actions. The evaluator
also does not provide durable intent/reconciliation for the gap between a
Discord REST action and NekoDB case persistence. No moderation action should
be enabled until that execution and audit lifecycle is implemented and tested.
