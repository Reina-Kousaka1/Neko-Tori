# Guild-scoped company portfolios

Neko-Tori exposes NekoDB's bounded company catalog through `/firmen` and the
`nya!firmen` or bot-mention prefix forms. Each member's portfolio is isolated
by guild and supports catalog/status, founding, renaming, revenue collection,
and upgrades. Every financial mutation carries the Discord invocation ID as a
durable idempotency key; a retry returns the saved result instead of applying
the change twice.

The command-definition example configures `firma` with `company_assets` and
keeps every command disabled. Enable and provision it only through the
documented NekoDB administration workflow. The server must run a NekoDB build
that supports the company portfolio fields in Protocol v1. Older servers or
definitions fail closed with a configuration error.

## Existing single-company data

NekoDB's legacy scalar company configuration and the multi-company catalog are
mutually exclusive modes for the `firma` definition. Updating this example does
not alter a persisted NekoDB definition or any company record. Existing
single-company records are never migrated, hidden, copied, or deleted by
Neko-Tori. If portfolio access encounters one, NekoDB returns
`COMPANY_LEGACY_CONFLICT`; the bot explains that an explicit migration or
administrative resolution is required and leaves the record unchanged.

Do not enable the portfolio definition on a database with legacy company
records until a separately reviewed migration or resolution plan exists.
Neko-Tori does not perform that migration.

## Financial behavior

NekoDB is authoritative for wallet balances, company ownership, stored purchase
terms, collection timestamps, ledger entries, and idempotency receipts. The
portfolio supports at most 16 configured company types per guild member.
Changing a catalog later does not retroactively change the stored terms of an
owned company. Neko Coins are virtual and have no cash or cryptocurrency
conversion.

The `/firma` single-company command remains available for databases configured
in legacy mode. `/firmen` is a separate interface for the multi-company mode;
the two modes must not be provisioned together under the same NekoDB `firma`
definition.

## Verification

Local adapter, registry, and mTLS integration tests use temporary stores,
synthetic certificates, and synthetic Discord identifiers. They do not connect
to Discord or production NekoDB services.
