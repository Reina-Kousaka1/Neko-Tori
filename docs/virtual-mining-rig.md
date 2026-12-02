# Virtual mining rig

`/rig status`, `/rig build`, `/rig power`, `/rig collect`, and `/strom zahlen`
use NekoDB's authenticated command protocol. The older `/mining` reward command
remains separate and unchanged.

The operator provisions a disabled-by-default `economy.mining-rig.v1`
definition named `rig`. Its purchase and electricity costs are NekoCoins. The
configured asset ID and produced units form a separate virtual balance; they
are not cryptocurrency, cannot be exchanged for NekoCoins, and have no value
outside this simulation.

A member may own one rig per Discord server. Building it, paying for a
24-hour cycle, the NekoCoin ledger entries, and idempotency receipts commit
atomically. A paid cycle cannot be charged twice. Production cannot be
collected before its deadline; completed cycles do not accumulate. Repeated
Discord interaction IDs return the original result, and concurrent collection
attempts credit the virtual asset once.

Existing rigs retain their asset ID, production amount, and prices from the
stored purchase definition. Changing an asset ID requires restoring the
original configured identifier; NekoDB fails closed instead of silently
moving the balance to a different virtual asset. New definitions remain
disabled until an operator provisions them for the intended NekoDB application
and namespace.

This feature simulates a fixed virtual economy. It does not create mining
hardware, query a blockchain, use an API key, create a wallet, or perform a
real-money conversion.
