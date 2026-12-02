# Virtual minigame wagers

All wagers are virtual Neko Coins stored by NekoDB. They have no real-money
value and cannot be converted to cryptocurrency or external payment methods.
Each wager is scoped to the invoking Discord guild and member.

## Rock, paper, scissors

`/rockpaperscissors choice:<rock|paper|scissors> [bet:<amount>]` and
`nya!rockpaperscissors <choice> [amount]` support both free play and optional
wagers. The free game works without a NekoDB wager definition. A wager requires
the NekoDB adapter and an enabled `economy.rockpaperscissors.v1` command
definition; the example configuration keeps it disabled by default.

The operator-configured `max_bet` bounds the stake (the engine also enforces a
hard ceiling), and `cooldown_ms` applies per member and guild. NekoDB chooses
its move using the operating system cryptographic random source. A win returns
2× the stake as a gross payout, a tie refunds the stake, and a loss returns
nothing. NekoDB applies the net wallet change and writes the ledger, cooldown,
result, and idempotency receipt in one transaction. Repeating the same Discord
interaction returns the recorded outcome; reusing its idempotency key with a
different choice or stake is rejected. If commit status cannot be confirmed,
the bot asks the user not to place another wager until that request is
reconciled.

The protocol command is restricted to this validated operation. The bot
validates the returned guild, member, choice, stake, outcome, payout, net
change, wallet balance, timestamp, and definition version before displaying
the result. The opponent's individual random choice is stored with the result
so exact retries do not reroll.

## Other minigames

Slots and coinflip have their own NekoDB wager definitions and documented
rules. Other games, including `/8ball`, remain no-stakes unless a separately
reviewed atomic NekoDB operation is implemented. No local in-memory wallet
fallback is used for wagered play.
