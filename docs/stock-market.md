# Virtual stock market

Neko-Tori exposes `/börse`, `/dividende`, and `/invest portfolio`, `/invest buy`,
`/invest sell`, and `/invest dividend`. The same handlers accept `nya!börse`,
`nya!dividende`, `nya!invest ...`, and
direct bot mentions. Market replies are private for slash interactions.

All prices, positions, balances, trades, wallet-history entries, and idempotency
receipts are owned by NekoDB. Tori has no local balance fallback. Trades are
guild isolated and commit the NekoCoin debit or credit, share position, ledger
entry, and replay receipt atomically. An uncertain commit is reported without
retrying the write. Reusing an idempotency key with a different payload is
rejected by NekoDB.

## Configure the market

Provision a `stocks` command definition in the NekoDB namespace used by
Neko-Tori. The example is disabled by default:

```json
{
  "name": "stocks",
  "version": 1,
  "kind": "economy.stockmarket.v1",
  "enabled": false,
  "stock_assets": [
    {
      "id": "moonlight",
      "name": "Moonlight Co.",
      "initial_price": 100,
      "minimum_price": 10,
      "maximum_price": 1000,
      "max_daily_move_bps": 500,
      "dividend_bps": 100
    }
  ]
}
```

Enable it only after deliberate operator provisioning. IDs are stable lowercase
ASCII asset IDs. Names are bounded plain text. Prices are whole NekoCoins per
share; daily movement is limited to 2,000 basis points. The first quote creates
the asset at its initial price. On the first operation of each later UTC date,
NekoDB chooses an integer movement uniformly within the configured positive or
negative bound, clamps the price to its configured floor and ceiling, and
persists that tick with the operation. Missed days do not compound. This is a
fictional simulation: it has no external price feed, real securities, or
cryptocurrency.

An asset may set `dividend_bps` from 0 to 1,000 (maximum 10%). `/dividende` and
`/invest dividend` pay each member at most once per UTC day. The payout is the
sum of current virtual price × held shares × dividend basis points, divided by
10,000 with fractional NekoCoins truncated. The first quote or trade of the day
applies the market's existing price tick before payout calculation. The payout,
wallet credit, ledger entry, day marker, and idempotency receipt commit atomically
in NekoDB. Repeating the same interaction returns its original receipt; a new
request on the same UTC day is rejected after the first payout. Assets without
a configured dividend, or portfolios whose computed payout is below one
NekoCoin, are not paid.

`/invest buy <asset> <shares>` and `/invest sell <asset> <shares>` accept whole
share counts from 1 through 1,000,000,000, subject to the wallet and configured
asset limits. `/invest portfolio` shows only the invoking member's positions in
the current guild. `/börse` shows the configured assets for the current guild.

## Rollout and limitations

The sample command definition is disabled; registering and enabling it is an
operator action. Do not copy production balances into development. NekoDB
stores virtual shares separately from NekoCoins and records each trade and
dividend in the wallet ledger. Separate virtual-economy features are documented
in `virtual-companies.md`, `virtual-loans.md`, `virtual-mining-rig.md`,
`virtual-properties.md`, and `virtual-crypto.md`. None of these simulations
represents real-world securities, businesses, property, mining, cryptocurrency,
or real-money conversion.
