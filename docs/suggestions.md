# Suggestions

`/suggestion` accepts an idea from 8 to 1,500 Unicode characters. The same
command is available through `nya!suggestion` and a direct bot mention. Slash
responses are private; prefix responses follow the visibility of the invoking
message.

Set `NEKOTORI_SUGGESTION_CHANNEL_ID` to one Discord guild text-channel ID to
enable delivery. Leave it empty to keep the command registered but unavailable.
The configured destination must belong to the invoking guild, and the bot must
have View Channel, Send Messages, and Embed Links permissions. The bot does not
create channels. Configure the destination as a place moderators are permitted
to review; the submitted text and submitting Discord user ID are posted there.
Mentions in submitted text are neutralized and Discord mention parsing is
disabled. One suggestion per guild/member per minute is allowed by a bounded
process-local cooldown; restarting the bot resets that cooldown.

Each submission is sent as an embed. The interaction request ID is used to
coalesce concurrent retries and remember the outcome for up to 24 hours within
the current process, with a bounded 4,096-entry receipt cache. If Discord's
response is ambiguous or an API request fails, the command does not claim
success and advises checking with a moderator before retrying. This cache is not
durable: restarting the bot loses those receipts, so this is not an exactly-once
delivery guarantee. NekoDB currently has no durable suggestion outbox or
delivery-receipt primitive; a durable queue should be added before treating
suggestion delivery as restart-safe.
