# Royal Ribbons member marketplace

Neko-Tori's `/market` command is backed by the `economy.marketplace.v1`
definition in NekoDB. Prefix and direct-mention forms use the same command
handler: `nya!market browse`, `nya!market list <item-id> <quantity> <price>`,
`nya!market buy <listing-id> <quantity>`, and
`nya!market cancel <listing-id>`.

All operations are limited to the invoking Discord server. The listing command
accepts only a configured canonical item ID; the name displayed to members
comes from NekoDB's product definition. Listing an item escrows the requested
quantity and prevents selling the last copy currently equipped. A successful
purchase atomically debits the buyer, credits the seller, transfers inventory,
updates the escrow, and records both ledger entries. Cancelling returns the
remaining escrow to its owner. Offers are priced in virtual Royal Ribbons;
there is no real-money conversion or payment integration.

Mutation requests use the Discord interaction/message request ID as a durable
idempotency key. Neko-Tori does not automatically retry a timed-out mutation.
If the commit result is unknown, the response tells the member not to repeat
the action until the wallet and listing are checked. Browsing uses a bounded,
stable cursor and shows eight listings per page. Listing quantity is limited
to 10,000, and NekoDB enforces the per-server active-listing limit.

The example command bundle includes a **disabled** marketplace definition.
An operator must review and provision it through the NekoDB administration
path before enabling the command. Its product list must match the IDs and
display names configured in the guild's boutique catalog. The Tori mTLS
principal needs `command-execute` in the `nekotori` namespace; no separate
wallet write permission or shared admin token is used.

Automated tests cover command validation, guild isolation, idempotent listing
and purchase, escrow and wallet changes, plus the DiscordGo slash handler over
a local synthetic mTLS NekoDB server. They do not register commands with
Discord or use a production database. Live registration and a controlled
Discord-server verification remain required before production use.
