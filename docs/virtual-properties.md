# Virtual properties

`/immobilie status`, `/immobilie kaufen`, and `/immobilie collect` use the
guild-scoped `economy.property.v1` NekoDB operation. Prefix and bot-mention
forms call the same handler.

The operator provisions a one-time purchase price and a fixed daily income,
each positive and capped at 1,000,000,000 NekoCoins. Each member can buy one
virtual property per guild. The first collection is available immediately;
later collections require 24 hours. Missed periods do not accumulate. The
property has no name, real-world title, transfer option, or cash value.

Purchase and income collection atomically update the property record, wallet,
ledger, history, and durable idempotency receipt. Exact retries replay their
stored result. A repeated purchase or early collection is rejected. Guild and
member IDs are part of the server-side storage scope. The example command
definition is disabled by default; changing it requires a version increment.
