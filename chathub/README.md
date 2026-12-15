# ChatHub extension

ChatHub is a separate Go module and optional companion service. It keeps the
fork's original module, authentication, transport and OpenAI-compatible
endpoints unchanged. It ports the repository/issue/PR mapping and MCP workflow
from the earlier gateway without copying account credentials or data.

The backend adapter only uses an explicitly configured, authorized
Conversations/Responses-compatible service. It does not implement credential
acquisition, cookie extraction, browser challenge negotiation, anti-bot
bypass, or automatic retry. Do not configure a backend unless its access
method and your intended use are permitted.

## Local projects versus ChatGPT Projects

Project entries are **local routing scopes**, not remote ChatGPT Projects.
They do not attach ChatGPT Web project instructions, files or history.
Conversation IDs exposed by ChatHub are local compatible API IDs (conv_...),
not consumer Web conversation IDs. With this repository's backend, ChatHub
conversations also retain a Web conversation and continue it on later turns,
so new conversations can appear in ChatGPT history for the configured account.
Existing local conversations without a Web link create one on their next turn.
Other compatible backends may behave differently. The old database cannot be
reused as-is; no automatic migration of remote Web IDs is provided.

## Run

Go 1.24 or later. Set the following variables privately in your environment.
Use different gateway and backend keys. The backend URL must include the
compatible API prefix (typically /v1), and be HTTPS except for local loopback.
There is no default backend URL or model.

```dotenv
CHATHUB_API_KEY=
CHATHUB_BACKEND_URL=
CHATHUB_BACKEND_KEY=
CHATHUB_MODEL=
```

For local execution export these variables, then run from chathub/:

```sh
go mod tidy
go test ./...
go run .
```

### Combined Compose deployment

From the repository root, create a private .env using chathub/.env.example
and a separate private .env.gptweb for the core's authorized configuration.
Set two distinct local service keys, CHATHUB_API_KEY and GPTWEB_API_KEY.
The latter protects the fork's local compatible API; neither key is an OpenAI
Platform API key. The core reads its existing configuration from the separate
file; do not put real credentials in Git. An empty core configuration can
start the service for liveness checks but is not sufficient for generation.

```sh
docker compose -f compose.chathub.yaml up -d --build
docker compose -f compose.chathub.yaml ps
```

Two services start by default: gptweb2api (core) and chathub (MCP/REST and
mapping). ChatHub shares the core's container network namespace so that the
existing cleartext-loopback-only backend policy is retained. Its backend URL
and local key are wired by Compose; there is no need to configure
CHATHUB_BACKEND_URL or CHATHUB_BACKEND_KEY separately in this mode.
Only ChatHub port 8080 is published on host loopback. Core port 8787 is
available only within the shared namespace. Each service has a separate
persistent volume. If recreating the core, use Compose to recreate ChatHub
as well so the shared namespace stays consistent. Health checks are
liveness only, not proof of an authenticated or ready upstream.
The optional tunnel profile requires a named Cloudflare Tunnel and a private tunnel token. Configure the tunnel
origin as http://mcp-proxy:8081. Only /mcp is proxied. Keep the tunnel
authenticated, add an Access policy if compatible, and never expose REST
administration or the backend credential. Start with:

```sh
docker compose -f compose.chathub.yaml --profile tunnel up -d --build
```

## Optional local scope and repository mapping

All endpoints except healthz require Authorization: Bearer plus the local
CHATHUB_API_KEY. Examples use a generic repository, not existing private data.

```sh
curl -X PUT http://127.0.0.1:8080/api/v1/projects \
 -H "Authorization: Bearer $CHATHUB_API_KEY" \
 -H "Content-Type: application/json" \
 -d '{"project_id":"erp","project_name":"ERP"}'

curl -X PUT http://127.0.0.1:8080/api/v1/repository-mappings \
 -H "Authorization: Bearer $CHATHUB_API_KEY" \
 -H "Content-Type: application/json" \
 -d '{"repository":"owner/repo","project_id":"erp"}'

curl -X POST http://127.0.0.1:8080/api/v1/ask \
 -H "Authorization: Bearer $CHATHUB_API_KEY" \
 -H "Content-Type: application/json" \
 -d '{"repository":"owner/repo","issue_id":1,"message":"Summarize this issue"}'
```

- GET /api/v1/projects lists local scopes.
- GET /api/v1/repository-mappings lists repository routing.
- DELETE /api/v1/repository-mappings?repository=owner/repo removes future routing.
- GET /api/v1/conversation-mappings lists conversation IDs and state.
- POST /api/v1/ask accepts repository, issue_id and/or pr_id, and message.
  Supplying both IDs links them to one conversation; conflicting links fail.
  Changing repository routing does not change existing conversations.
  If no project is found for a new repository/issue/PR mapping, ChatHub
  creates an unscoped conversation automatically. Project registration is
  optional; its project_id is an empty string in the API response and NULL
  in SQLite. Existing conversations retain their original scope (including
  no scope). Explicit PUT of an unknown or ambiguous project still fails.
  This fallback does not apply to database errors or upstream denials.
  The old NOT NULL mapping schema is migrated transactionally at startup;
  back up the SQLite volume before upgrading. No volume reset is required.

## Codex MCP

```toml
[mcp_servers.chathub]
url = "http://127.0.0.1:8080/mcp"
bearer_token_env_var = "CHATHUB_API_KEY"
startup_timeout_sec = 15
tool_timeout_sec = 1800
```

The chatgpt_ask tool has the same inputs as /api/v1/ask and returns mapping
metadata plus final text. SSE mode sends an immediate comment, periodic
heartbeats, then a final JSON-RPC response; no partial tokens. The server
implements a stateless subset of Streamable HTTP. No archive/merge/write
operation is exposed. Any returned content is untrusted data.

Optional `model` and `reasoning_effort: "high"` select the model per request
and request High thinking. High maps to the observed ChatGPT Web value
`thinking_effort: "extended"`; the upstream may reject or route the request
according to account access and model availability.

## Persistence and operational safety

SQLite stores local project/repository/issue/PR mappings, binding IDs and
pending state, not prompts or answers. The configured compatible backend
may store full conversation history and Responses data independently.
Use a dedicated backend account/project and database. This is a single-trust
domain service, not a multi-tenant authorization boundary.

Before any generation, ChatHub persists a pending reservation. After creation
it records the compatible conversation ID before sending the message. An
error, interrupted request, or crash leaves the mapping pending, including
for existing conversations. There are no retries, auto-reconciliation or
automatic deletion. Inspect the backend and mapping offline, with the service
stopped and database backed up, before resolving pending records. Do not
blindly reset pending state: a turn might already have been accepted.
A backend returning success does not by itself prove its own storage is
durable. Do not use this extension for sensitive workflows without validating
the selected backend's persistence and access policy.

The service runs as a nonroot user, binds to loopback on the host in Compose,
and rejects browser Origin headers on protected endpoints. Keep data volume
private and credentials out of Git and logs.

## Test status

Mock HTTP/SQLite tests cover new and continued conversations, mapping
conflicts, pending-state recovery across restart, auth and MCP SSE, and
upstream denial. CI runs test, race detector, vet and a Docker build.
The companion module resolves its SQLite dependency with go mod tidy;
the initial dependency checksum file must be generated in a networked
environment and reviewed. No live account tests are included. The combined Compose topology has a configuration and local liveness smoke test in CI; it does not send prompts or use real account credentials.
