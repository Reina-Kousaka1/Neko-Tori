# NekoDB vector storage

Neko-Tori's database adapter can create guild-scoped vector collections, upsert,
read and delete vectors, and run exact top-k similarity searches through the
existing authenticated NekoDB connection. Data remains in NekoDB's encrypted,
transactional store; this integration adds no separate vector database.

The adapter exposes cosine similarity, dot product and L2 distance. Search
results retain NekoDB's deterministic ordering and bounded top-k behavior.
Collection dimensions are fixed at creation. The current NekoDB protocol caps
vectors at 2,048 dimensions, collections at 1,000 records, and a search at 100
results. Invalid dimensions, non-finite values, malformed responses, and
cross-guild result shapes fail closed.

Every request is bound to the configured Neko-Tori namespace and the guild ID
provided by the trusted Discord interaction context. NekoDB separately checks
the mTLS client identity, namespace, role, and operation grant. The example
principal configuration grants the five vector operations to Neko-Tori; apply
the same grants to the actual Neko-Tori principal only when vector features are
intended. Existing `RequiredOperations` remain the baseline adapter grants, so
deployments that do not use vectors are not forced to grant them.

Neko-Tori does not generate embeddings or call an AI provider. Callers must
provide finite vectors from an authorized application. No embedding model,
provider credentials, or semantic content pipeline is configured here.

The repository includes adapter validation tests and an isolated TLS 1.3/mTLS
integration test against a fresh encrypted NekoDB store. These tests use
synthetic guilds and vectors and do not connect to production services.
