# Codex Desktop embedded ChatGPT chat transport

Last inspected: 2026-08-01 (Asia/Taipei)

This note records a static, credential-free inspection of the locally installed
Codex Windows package `OpenAI.Codex_26.721.11231.0`. It covers the embedded
ordinary ChatGPT chat client only. It excludes Codex agent endpoints,
`/backend-api/codex/*`, ChatGPT Work, stored credentials, cookies, and token
values.

## Confirmed transport sequence

The packaged renderer contains a dedicated ChatGPT Web client with the base
`https://chatgpt.com/backend-api`. Its normal chat path is:

1. `GET /models?iim=false&include_icons=false`
2. `POST /sentinel/chat-requirements/prepare`
3. optional `POST /f/conversation/prepare`
4. `POST /f/conversation` as an SSE stream
5. `POST /f/conversation/resume` for stream resumption

This is not the Codex Responses transport.

## Integrity preparation

On Windows, the renderer calls the Sentinel prepare endpoint with a
browser-context request descriptor. It maps the response to these request
header names:

- `OpenAI-Sentinel-Chat-Requirements-Token` when a final `token` is returned
- `OpenAI-Sentinel-Chat-Requirements-Prepare-Token` when only a
  `prepare_token` is returned
- `OpenAI-Sentinel-Proof-Token` when proof-of-work is requested
- `OpenAI-Sentinel-Turnstile-Token` when a browser challenge is requested

The packaged client performs this work in the renderer/browser context. On
Apple Silicon it instead supports a native DeviceCheck/App Attest branch. The
Windows preload explicitly reports native DeviceCheck as unsupported.

The gateway must not copy the renderer's internal `X-OpenAI-Attach-*` control
headers upstream. Those flags are consumed by the Electron main-process fetch
wrapper to attach authentication, desktop surface metadata, and integrity
state.

## Conversation preparation and stream

The client prepares integrity first. When conversation preflight is used, it
then calls `/f/conversation/prepare`, sending a previous conduit token or the
literal no-token marker. A successful response contributes a new
`x-conduit-token`. The SSE `/f/conversation` request combines that conduit with
the current integrity headers.

If an in-flight preflight completes before the stream starts, the request body
records `client_prepare_state` as success or failure. If preparation fails, the
client falls back to integrity-only stream headers instead of treating the
failure as expired authentication.

## Authentication and persistent integrity state

Renderer requests are passed to the Electron main process. The host fetch
wrapper obtains the current ChatGPT bearer from the app-server connection,
attaches it only to approved OpenAI/ChatGPT origins, refreshes once after an
authenticated HTTP 401, and uses Electron session cookies for desktop-surface
requests.

The host also maintains an opaque integrity state:

- request header: `X-OAI-IS`
- response update header: `X-OAI-IS-Update`

Updates are accepted only when they match the expected previous state. This is
a separate lifecycle from the short-lived Sentinel and conduit headers.

## Implications for gptweb2api

1. Model discovery and chat integrity are independent; successful `/models`
   does not prove the conversation preflight is complete.
2. A long-running deployment needs a renewable credential source plus an
   operator-controlled browser/session requirements provider.
3. The broker allowlist must accept the Sentinel prepare-token header as well
   as the final requirements-token header.
4. The current `prepare-context-v1` broker can supply one request's short-lived
   headers, but it does not yet model the opaque `X-OAI-IS` response-update
   lifecycle. That remains a reliability gap for a truly unattended service.
5. Copying packaged challenge algorithms into the gateway would tightly couple
   it to private, changeable anti-abuse code. The durable design is to keep
   browser-owned integrity work behind the broker boundary and version that
   boundary independently.

## App-server and Electron boundary (Windows verification)

The generated app-server `ClientRequest` schema was checked for an ordinary
ChatGPT conversation method. It exposes Codex agent methods such as
`thread/start` and `turn/start`, plus account/model/configuration methods, but no
RPC corresponding to the renderer's `/f/conversation` Chat transport. Mapping
an OpenAI-compatible Chat endpoint to `turn/start` would silently switch from
ordinary ChatGPT Chat to the Codex agent and is not a faithful implementation.

The Electron main bundle does contain a first-party fetch wrapper. It obtains a
bearer from its app-server connection, manages opaque `X-OAI-IS` state, retries
one 401, and services renderer fetch messages. The preload exposes this only to
the isolated renderer through `electronBridge.sendMessageFromView` and a
transferred `connect-app-host` `MessagePort`. No localhost listener, public
named-pipe protocol, or app-server RPC for that wrapper was found. An unrelated
process cannot call it merely by possessing `auth.json`.

An operator test launched the bundled official `codex.exe app-server` with its
home pointed at the supplied `.codex-auth` directory. Results were recorded
without token values:

- `initialize`: succeeded
- `account/read` with proactive refresh: JSON-RPC `-32600`, because plan type
  metadata required by current ChatGPT authentication was absent
- legacy `getAuthStatus` with refresh enabled and token output disabled:
  succeeded but returned `requiresOpenaiAuth: true` and no token

The supplied document had only flat `access_token`, `account_id`, `expires`,
and `refresh_token` fields. It lacked the current Codex `tokens.id_token` shape,
and its access-token expiry was in the past. This establishes that the file is
not a usable hidden route into the embedded ordinary Chat transport.
