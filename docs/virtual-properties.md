# Virtual properties

`/immobilie` uses NekoDB's guild-scoped `economy.property.v1` operation.
Slash, `nya!` prefix, and bot-mention forms share the same command handler.

New definitions can provide a bounded catalog of up to 16 virtual property
types. Each entry has a stable lowercase ID, display name, fixed NekoCoins
purchase price, and fixed daily NekoCoins income. A member can own one of each
type per guild. Use `/immobilie katalog` (or `nya!immobilie katalog`) to see
the available IDs and holdings. `/immobilie kaufen property_id:<id>` buys a
type, and `/immobilie collect property_id:<id>` collects its income. Prefix
forms accept the ID as the second word, for example `nya!immobilie kaufen
cottage`. The optional ID on `status` checks one catalog entry.

Each purchased asset's first collection is immediately available; later
collections require 24 hours per asset. Missed periods do not accumulate.
Prices and income do not fluctuate. These are fictional server-scoped game
assets with no transfer, real-world title, or cash value.

Purchase and income collection atomically update the property record, wallet,
ledger, history, and durable idempotency receipt. Exact retries replay their
stored result. A repeated purchase or early collection is rejected. Catalog
mutations, wallet changes, history, and ledger entries share one transaction.
Guild and member IDs are part of the server-side storage scope. The example
v2 definition retains the legacy fixed-property fields alongside the catalog,
so existing `/immobilie status`, `kaufen`, and `collect` forms without a
property ID continue to use the old record. Portfolio records use separate v2
keys; old holdings are not silently migrated or mixed into the catalog. Keep
the legacy fields while old records need access. Updating catalog prices does
not reprice assets already purchased; their purchase price and income stay in
the stored asset record. The example definition is disabled by default;
changing a provisioned definition requires a version increment.
