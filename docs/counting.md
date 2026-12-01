# Shared counting channel

Configure `NEKOTORI_COUNTING_CHANNEL_ID` with one Discord text-channel ID to
enable message counting. Leave it empty to disable message interception.
`/counting` reports the next value when the database principal supports the
NekoDB `counter-read` and `counter-write` operations.

The channel starts at 1. A message containing exactly the next positive decimal
integer advances the guild's counter. Any other ordinary message resets it so
the next accepted value is 1. Bot messages, direct messages, commands, and
bot-only mentions are not counted. State is persisted in the existing,
guild-scoped NekoDB counter; Discord message IDs are idempotency keys, so a
redelivery cannot apply a message's transition twice.

Gateway events are placed on a bounded queue and processed one at a time.
If the queue is full, the message is rejected visibly and must be resent. The
current NekoDB contract provides atomic increments and durable idempotency but
not compare-and-swap or distributed ownership. Therefore run exactly one active
Neko-Tori process per NekoDB namespace while counting is enabled. A second
process could race between reading the expected value and applying its
increment/reset. Cross-process safety requires a future NekoDB CAS/fencing
primitive; this implementation does not claim it. A CAS primitive has since
been added in the separate local NekoDB checkout, but this Tori repository is
still pinned to a protocol client version without that field. Counting remains
single-process until the compatible NekoDB version is available and Tori's
adapter is updated and tested against it.

The counter is scoped by Discord guild, even if the configured channel belongs
to only one server. Configure only the intended shared counting channel.
