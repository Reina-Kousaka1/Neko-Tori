# Security status

Neko-Tori currently contains configuration validation only; no Discord gateway
or NekoDB network client is implemented. Tests use synthetic credentials.

- Keep bot tokens, database keys, client private keys, and `.env` files out of
  Git and logs.
- The future NekoDB connection must use TLS and per-application credentials.
- Database namespace and command permissions must be enforced server-side.
- Do not start the bot with production credentials while gateway and command
  authorization are still under development.
