# Career progression

Neko-Tori exposes `/career` through the shared slash, `nya!` prefix, and direct
mention registry. The command is guild-only and uses private slash replies.
Available actions are:

- `career profile` — show all configured paths and progress.
- `career select ballet|volleyball|cheer` — select a path.
- `career practice class|court-practice|squad-practice` — perform the selected path's configured action.

Career action definitions may also include `required_level`. A locked action is
shown in the selected career profile and NekoDB rejects it until the member's
career reaches that level. The sample Ballet definition includes a level-2
`showcase`; its XP and Ribbon reward are illustrative and should be reviewed
before the operator enables the command.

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

No real-money conversion, cross-server progression, general prerequisite
unlock tree, or live slash-command registration is included. The command
remains unavailable until the NekoDB definition is provisioned and Discord
slash registration is enabled by the operator.
