# Virtual bounty economy

Neko-Tori's `/bounty` command and `nya!bounty` / mention form use NekoDB's
`economy.bounty.v1` command. The example command definition is disabled by
default; an operator must explicitly provision it with a `bounty_max_reward`
limit before the feature accepts requests.

## Lifecycle

- `create <amount> <task>` debits the creator and credits a guild-scoped escrow
  account in one NekoDB transaction. A bounty is not published if escrow fails.
- `claim <id>` assigns an open bounty to one other guild member. The creator
  cannot claim their own task.
- `approve <id>` is restricted to the creator and atomically transfers the
  escrowed reward to the claimant. The terminal state prevents a second payout.
- `decline <id>` is restricted to the creator and returns a claimed bounty to
  the open state without moving funds.
- `cancel <id>` is restricted to the creator; it can close an open or claimed
  bounty and atomically refund the escrow.
- `status <id>` and `list` are read-only and scoped to the current Discord
server. Listing returns at most 20 active records.

Every mutation requires a durable idempotency key. Reusing the same key and
payload returns the stored result; reusing it for different input is rejected.
Concurrent claims are serialized by NekoDB's transaction conflict control.
Amounts are whole virtual NekoCoins only; there is no real-money or external
crypto path. Each bounty has a bounded transition history and a single terminal
cancel escape path so a full non-terminal history cannot strand escrow.

The task description is stored as supplied after validation. The Discord reply
uses plain text and does not enable user or role mentions. This is a task-reward
workflow, not a member-targeted bounty or moderation feature.
