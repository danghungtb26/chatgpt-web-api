# Research: ChatGPT OAuth auth path from OpenAI Codex

Date: 2026-08-01

Goal: determine whether ChatGPT OAuth credentials used by OpenAI Codex can authenticate the **normal ChatGPT Web conversation endpoint**, without changing the workload to Codex.

## What OpenAI Codex proves

Public `openai/codex` source currently shows:

1. Interactive sign-in uses `https://auth.openai.com/oauth/authorize` with PKCE.
2. Requested scope is:

   `openid profile email offline_access api.connectors.read api.connectors.invoke`

   There is no explicit `codex` scope or `audience` parameter in the authorization URL construction.
3. ChatGPT OAuth requests use the OAuth `access_token` as a bearer token.
4. For ChatGPT-backed requests, Codex also sends `ChatGPT-Account-ID` when an account/workspace ID is available.
5. Codex's own model provider still defaults ChatGPT auth to `https://chatgpt.com/backend-api/codex`, so Codex source alone does **not** prove the token is accepted by the normal Web conversation endpoint.
6. Codex keeps a narrow, process-level ChatGPT cookie jar for Cloudflare infrastructure cookies only (`__cf_bm`, `_cfuvid`, `cf_clearance`, etc.). It explicitly refuses to persist ChatGPT account/session cookies in that jar.
7. The app-server supports externally managed `chatgptAuthTokens`: a host application supplies `accessToken`, `chatgptAccountId`, and optionally `chatgptPlanType`. The generated protocol comment says the access token is used for backend API requests.
8. When externally managed ChatGPT auth gets an Unauthorized response, Codex asks the host to refresh the credentials and receives a fresh `{accessToken, chatgptAccountId, chatgptPlanType}` snapshot. This suggests the clean architecture is to keep credential lifecycle outside the transport client.
9. Codex parses the externally supplied access token as a ChatGPT JWT, then overlays the explicitly supplied account/workspace ID. This supports treating the token and account ID as separate pieces of request auth state.
10. Codex treats thread `originator` values as trusted product/billing attribution. Recent changes persist and forward recognized thread originators to first-party APIs. We should not treat `originator` as an auth shortcut or synthesize a Desktop/ChatGPT product identity in this gateway.
11. Codex's Cloudflare cookie work is explicitly about load-balancer/edge affinity for first-party ChatGPT HTTP traffic. It is not a general session jar and not evidence of a challenge bypass.
12. Codex Desktop can request a signed-app-provided attestation and attach it as `x-oai-attestation` on selected ChatGPT Codex request paths. The CLI/app-server does not generate the underlying platform attestation itself. This makes spoofing a Desktop product identity a worse architectural direction, not a shortcut for normal Chat Web.

## Independent evidence for normal ChatGPT Web

A public third-party capture dated 2026-07-20 reports an authenticated ChatGPT Desktop request:

- `POST /backend-api/f/conversation`
- response `200 text/event-stream`
- `Authorization: Bearer ...` described as the same ChatGPT OAuth family as Codex
- `chatgpt-account-id` present

This is strong evidence for the experiment, but it is not OpenAI documentation and should be independently verified.

The same capture reports that anti-abuse requirements remain present. Therefore:

**OAuth bearer auth may remove the NextAuth cookie/session-exchange dependency, but it does not prove that bot-defense/challenge requirements disappear.**

The successful capture also gives a newer fresh-chat request shape. Useful compatibility fields include:

- `parent_message_id: "client-created-root"`
- `client_prepare_state: "none"`
- timezone name and offset
- `supported_encodings: ["v1"]`
- buffering support
- message serialization metadata
- primary-assistant conversation mode
- minimal client context such as `client_contextual_info.app_name = "chatgpt.com"`

These are protocol-shape findings, not challenge bypass mechanisms.

## Web catalog and stream findings

Separate 2026 observations of normal authenticated ChatGPT Web traffic confirm:

- `GET /backend-api/models` is the model catalog endpoint. A 2026-07-29 observation included the GPT-5.6 generation, so the gateway now discovers models dynamically instead of relying only on a static list.
- Modern `/backend-api/f/conversation` streams can announce `event: delta_encoding` with `data: "v1"`, then carry `event: delta` JSON-patch frames using `p`, `o`, and `v` fields.
- Bare `{"v": ...}` frames continue the previous patch path/op.
- Root `add` frames can switch between multiple messages in one turn, including assistant-to-tool messages, tool results, and the final user-visible assistant message.
- Internal assistant messages can have recipients such as `web.run`; tool messages can be visually hidden. These must not be forwarded as normal assistant output.
- Patch `append` can target map-valued metadata as well as text/list values, so map append must preserve existing keys rather than replacing the whole object.

The implementation therefore tracks v1 patch state, supports add/replace/append/remove/bulk-patch operations, preserves old cumulative-message compatibility, and only emits user-visible assistant messages.

## Implementation decision

`gptweb2api` supports two auth sources:

- OAuth-first: direct access token + optional ChatGPT account ID.
- Cookie fallback: NextAuth session cookie -> `/api/auth/session` -> short-lived access token.

Both feed the same normal ChatGPT Web transport (`/backend-api/f/conversation`). The OAuth path never changes the backend to `/backend-api/codex/*`.

The auth layer follows Codex's external-auth separation: a credential file source is hot-reloadable, with a short metadata-check cache. A 401 invalidates that source cache so the next request picks up host-side token rotation without restarting. OAuth refresh-token ownership stays with the host/user-side login application, not the transport client.

The conversation payload now uses the modern fresh-chat envelope above. OAI client version/build metadata is optional and operator-supplied rather than hard-coded from a captured production browser. The gateway deliberately does not synthesize `originator`.

`GET /v1/models` uses the same account auth to query `/backend-api/models`, filters unavailable/hidden entries, deduplicates IDs, and briefly caches successful results per account. A small fallback catalog remains only so clients can initialize when the private catalog is temporarily unavailable.

## Cloudflare cookie handling and diagnostics

We copied the architectural idea, not any challenge bypass:

- only known Cloudflare infrastructure cookie names are managed by the HTTP jar;
- ChatGPT account/session cookies remain outside the jar;
- normal server `Set-Cookie` rotations can be retained;
- no TLS fingerprint spoofing, Turnstile solving, Sentinel solving, or attestation forgery is implemented.

For diagnostics, the gateway distinguishes a Cloudflare Challenge Page from a generic 403 when the upstream response carries the documented `cf-mitigated: challenge` marker. It retains only bounded metadata such as status, `cf-ray`, request ID, and `Retry-After`; arbitrary upstream HTML and credential-adjacent response bodies are not dumped.

## Remaining questions

1. Does a current operator-owned Plus OAuth access token receive 2xx from `/backend-api/f/conversation` with the updated fresh-chat payload?
2. Which `ChatGPT-Account-ID` value is required for personal Plus vs workspace plans?
3. Which OAI device/session/client metadata fields are currently mandatory for a normal authenticated Web conversation?
4. Can legitimate requirements state be observed/classified well enough to distinguish missing protocol state from a real challenge without implementing a solver?
5. Can valid server-issued CF affinity cookies plus OAuth auth reduce challenge frequency enough for a browserless steady state?
6. What are the minimum continuation/prepare/resume fields required for reliable saved-conversation reuse and stream reconnection?

## Source paths and commits inspected

- `openai/codex/codex-rs/login/src/server.rs`
- `openai/codex/codex-rs/login/src/token_data.rs`
- `openai/codex/codex-rs/login/src/auth/manager.rs`
- `openai/codex/codex-rs/model-provider/src/auth.rs`
- `openai/codex/codex-rs/model-provider/src/bearer_auth_provider.rs`
- `openai/codex/codex-rs/model-provider-info/src/lib.rs`
- `openai/codex/codex-rs/http-client/src/chatgpt_cloudflare_cookies.rs`
- `openai/codex/codex-rs/http-client/src/chatgpt_hosts.rs`
- `openai/codex/codex-rs/app-server/src/external_auth.rs`
- `openai/codex/codex-rs/app-server-protocol/schema/typescript/v2/LoginAccountParams.ts`
- `openai/codex/codex-rs/app-server-protocol/schema/typescript/v2/ChatgptAuthTokensRefreshParams.ts`
- `openai/codex/codex-rs/app-server-protocol/schema/typescript/v2/ChatgptAuthTokensRefreshResponse.ts`
- `openai/codex` commit `b5866eebd631a62a1f3f29ac5e44752e38949c73` (Cloudflare affinity cookies)
- `openai/codex` commit `1acb722e8afeba0cd54c9019f140830d05fdf5e7` and follow-ups (thread originator propagation)
- `openai/codex` commit `78ba047bdae3db0342dee11d8d9ef5582fe8ce49` (originator forwarding for first-party extensions)
- `openai/codex` commit `5f4d0ec343d807f6932e6bdc5785dc5a127ac409` (Desktop attestation plumbing for scoped Codex paths)
- third-party 2026 normal-Web protocol captures covering `/backend-api/f/conversation`, `/backend-api/models`, and v1 patch streams
