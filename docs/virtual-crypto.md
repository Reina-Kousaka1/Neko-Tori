# Virtual token market

Neko-Tori exposes `/crypto market`, `/crypto wallet`, `/crypto buy`, and
`/crypto sell`. The same command layer accepts `nya!crypto ...` and direct bot
mentions. Slash replies are private. A token position belongs to one member in
one guild and is separate from the member's NekoCoin wallet.

## Server-side setup

A trusted NekoDB operator must provision the `crypto` command definition with
kind `economy.crypto.v1`, version `1`, and up to 16 unique token definitions.
Each definition has a lowercase stable `id`, a display `name`, and an integer
`price_nekocoins` from 1 through 1,000,000,000. The checked-in example is
disabled. The bot needs its normal `command-execute` permission; it must not
receive `command-register`.

Rates are fixed operator-configured exchange values. Buying debits
`units × price_nekocoins` NekoCoins; selling credits that amount at the active
configured rate. Changing a rate therefore changes future sale proceeds for
existing holdings and should be treated as an explicit economy policy change.
These tokens have no real-world value and are not connected to a blockchain,
external price feed, or wallet.

## Reliability

NekoDB commits the token position, NekoCoin wallet change, transaction ledger,
and idempotency receipt atomically. Buy/sell retries use the Discord request ID
as the stable operation identity. Market and wallet are read-only and do not
create durable receipts. The adapter does not retry writes after an uncertain
network result; the response instructs the user to check wallet/holdings before
retrying. Storage limits and guild isolation are enforced by NekoDB.

## Verification

The Go test suite includes adapter validation, shared command routing, and a
local synthetic mTLS integration using a temporary encrypted NekoDB store. The
integration checks market reads, buy replay, wallet state, selling, and guild
isolation. It does not connect to Discord or any external cryptocurrency
service.
