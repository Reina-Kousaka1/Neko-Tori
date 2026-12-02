# Virtual stock market

Neko-Tori exposes `/börse` and `/invest portfolio`, `/invest buy`, and
`/invest sell`. The same handlers accept `nya!börse`, `nya!invest ...`, and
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
      "max_daily_move_bps": 500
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
fictional simulation: it has no external price feed, dividends, real securities,
or cryptocurrency.

`/invest buy <asset> <shares>` and `/invest sell <asset> <shares>` accept whole
share counts from 1 through 1,000,000,000, subject to the wallet and configured
asset limits. `/invest portfolio` shows only the invoking member's positions in
the current guild. `/börse` shows the configured assets for the current guild.

## Rollout and limitations

The sample command definition is disabled; registering and enabling it is an
operator action. Do not copy production balances into development. NekoDB
stores virtual shares separately from NekoCoins and records each trade in the
wallet ledger. This feature does not implement companies, dividends, loans,
mining, property, virtual crypto assets, or real-money conversion.
