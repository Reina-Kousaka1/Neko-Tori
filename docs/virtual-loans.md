# Virtual NekoCoin loans

Neko-Tori's `/kredit` command is backed by the `economy.loan.v1` command in
NekoDB. Prefix and bot-mention invocations use the same command handler:

- `/kredit status`, `nya!kredit status`, or `@NekoTori kredit status`
- `/kredit borrow amount:<amount>`
- `/kredit repay amount:<amount>`

Loan commands are disabled until an operator provisions an enabled NekoDB
command definition for the Tori namespace. The example bundle contains a
disabled sample with a 1,000 NekoCoin principal limit and a 500 basis-point
one-time fee. Those sample terms are illustrative and are not enabled defaults.

The engine permits one outstanding loan per guild member. Borrowing credits the
wallet and records the debt, fee, transaction history, ledger entry, and durable
idempotency receipt in one NekoDB transaction. The fee is calculated once as
`ceil(principal * interest_bps / 10,000)`; it is not compounded. Repayment is
partial or full, removes the same amount from the wallet and debt, and cannot
exceed the outstanding debt. Repayments are constrained by the configured
principal limit per operation.

The Discord interaction ID is converted to a namespaced idempotency key and
reused for retries. A retry of the same request returns the recorded outcome;
reusing the key with a different payload is rejected. If NekoDB reports an
unknown commit outcome, Tori asks the user to check status before creating a new
request. Tori does not keep a local balance fallback.

NekoDB's sample command definition is in
`config/nekotori-command-definitions.example.json`. To enable lending, provision
an operator-reviewed definition in the NekoDB namespace with `kind` set to
`economy.loan.v1`, a positive `loan_limit`, and `loan_interest_bps` from 0 to
10,000. Increase the definition version whenever the terms change.

Virtual loans have no real-money value and do not connect to payment or
cryptocurrency services.
