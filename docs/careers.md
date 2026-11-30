# Career progression

Neko-Tori exposes `/career` through the shared slash, `nya!` prefix, and direct
mention registry. The command is guild-only and uses private slash replies.
Available actions are:

- `career profile` — show all configured paths and progress.
- `career select ballet|volleyball|cheer` — select a path.
- `career practice class|court-practice|squad-practice` — perform the selected path's configured action.

Career action definitions may include `required_level` and `required_item_id`.
The item must be owned and equipped in the same server. The selected career
profile reports unmet requirements, and NekoDB checks them atomically before
awarding XP or Ribbons. Actions may also list up to eight completed-action
prerequisites by `career_code` and `action_code`, including prerequisites in
other career paths. Definitions must reference existing actions and form an
acyclic graph. The profile shows each unmet step. The checks run in the same
NekoDB transaction as XP, wallet, ledger, cooldown, and idempotency updates.
The sample Ballet `showcase` requires level 2, the `moon-bow`, and a configured
prior practice; all example values are illustrative and require operator
review.

The configured sample is deliberately disabled. A trusted operator must
register or enable the `career` command definition in NekoDB before the command
can change state. Its data-only definition supports at most three paths and
eight actions per path. Every action requires positive XP, a non-negative
virtual Royal Ribbons reward, and a cooldown of at least one minute. Career
switch cooldowns are separate. Guilds and users have separate progress; career
XP is separate from global profile XP and follows NekoDB's configured level
formula. Practice XP, wallet credit, ledger history, cooldown, and idempotency
receipt commit atomically.

Use a stable Discord invocation ID for selection and practice retries. If the
client times out, repeat the same invocation rather than creating a new one;
the bot does not automatically retry an uncertain write. A repeat with the same
key and payload returns the original result. A changed payload under that key
is rejected.

No real-money conversion or cross-server progression is included. The bounded
data-only prerequisite graph cannot execute scripts or expressions. Live slash
command registration remains opt-in; the command remains unavailable until
the NekoDB definition is provisioned and Discord registration is enabled by
the operator.
