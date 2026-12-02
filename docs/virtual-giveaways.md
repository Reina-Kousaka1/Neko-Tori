# NekoCoin giveaways

`/giveaway` is available through slash commands, the `nya!` prefix, and direct
bot mentions. Its subcommands are `create`, `list`, `status`, `enter`, `end`,
and `cancel`.

Creating a giveaway transfers a positive NekoCoin prize from the creator's
wallet into NekoDB escrow. The enabled `economy.giveaway.v1` definition sets
the maximum prize. Each Discord member can enter once; NekoDB caps a drawing
at 5,000 participants and a server at 50 open drawings. The creator may end
or cancel an open giveaway. Ending selects one participant with cryptographic
randomness and transfers the prize in the same NekoDB transaction. If no one
entered, the escrow is returned to the creator. Cancelling also refunds the
creator. No local balance fallback is used.

The drawing has no automatic deadline. Its creator must close it explicitly.
Command replies are ephemeral; `list` lets members discover open drawings.
Neko-Tori does not post an automatic public announcement. Titles are mention
neutralized in replies. The draw, entries, escrow movements, and request
idempotency are durable and isolated by guild in NekoDB.

Enable the matching command definition only after reviewing the prize limit
for the server. An example, disabled definition is in
`config/nekotori-command-definitions.example.json`. The server-side definition
must be registered in NekoDB; enabling only the Discord command is not enough.

An uncertain database result is not retried with a new request identifier.
Check `/giveaway status <id>` before attempting another action. This feature
does not involve real money or external cryptocurrency.
