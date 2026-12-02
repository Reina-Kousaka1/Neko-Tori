# Suggestions

`/suggestion` accepts an idea from 8 to 1,500 Unicode characters. The same
command is available through `nya!suggestion` and a direct bot mention. Slash
responses are private; prefix responses follow the visibility of the invoking
message.

Set `NEKOTORI_SUGGESTION_CHANNEL_ID` to one Discord guild text-channel ID to
enable delivery. Leave it empty to keep the command unavailable. The configured
destination must belong to the invoking guild, and the bot must have View
Channel, Send Messages, and Embed Links permissions. The bot does not create
channels. Configure the destination as a place moderators are permitted to
review; the submitted text and submitting Discord user ID are posted there.
Mentions in submitted text are neutralized and Discord mention parsing is
disabled.

Suggestion delivery is persisted through NekoDB's `suggestion-outbox` command
(`suggestion.delivery.v1`). Provision that command disabled in the example
definition and enable it only for Neko-Tori's principal with the intended
namespace and guild scope. NekoDB stores the bounded outbox in its encrypted,
transactional storage. Each Discord interaction ID is the stable delivery key;
reusing it with different text is rejected. The default retention is seven
days, configurable in NekoDB from 24 hours to 30 days. The per-member one-minute
cooldown remains process-local and resets after a restart.

Tori enqueues the suggestion before contacting Discord. A confirmed Discord
message ID is persisted and the suggestion text is erased from the receipt.
Pending records are resumed by the startup worker after the gateway is ready.
If Discord may have accepted a send but Tori cannot confirm it, the record is
marked `unknown` and is never automatically resent. This prevents a retry from
creating an avoidable duplicate, but does not claim exactly-once delivery; a
moderator must resolve an unknown record manually. Expired claims are converted
to unknown during bounded maintenance, and expired records are pruned according
to NekoDB retention.

The command fails closed if NekoDB is unavailable, the outbox command is not
enabled for the Tori principal, the configured destination is missing, or the
bot lacks posting permissions. No suggestion text is sent to general logs.
