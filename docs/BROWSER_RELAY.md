# Persistent Embedded ChatGPT Frontend

The embedded frontend is a localhost-only transport for normal ChatGPT Chat
conversations when browserless requests are rejected by request-scoped integrity
checks. It runs the official ChatGPT frontend in a persistent Chrome profile and
supplies the OAuth credential from a local credential file at the host transport
boundary. It never uses Codex generation or ChatGPT Work. On Windows, normal
headed Chrome runs on a private Win32 desktop because headless Chrome can receive
a challenge for an otherwise valid session; no operator-visible browser window
is created.

There is no separate browser login. The official page owns the current prepare,
Sentinel, proof, Turnstile, conduit, and frontend state lifecycle. The gateway
does not generate, persist, log, or return those values.

## One-time setup on Windows

```powershell
.\scripts\local.ps1 setup `
  -CredentialFile 'C:\Users\you\.codex\auth.json' `
  -EmbeddedFrontend `
  -Listen '127.0.0.1:8788'
.\scripts\local.ps1 start
.\scripts\local.ps1 doctor
.\scripts\local.ps1 install
```

`setup` creates random gateway and internal transport keys in the Git-ignored
`.env`, creates persistent data/profile paths under the user's local application
data directory, and installs the small Playwright runtime when needed. `start`
builds and launches the gateway plus a relay supervisor. The supervisor starts
the relay child, restarts it with bounded backoff if it exits, and restarts a
child whose health endpoint is unreachable, long-unready, or reports a hung
operation. `stop`
terminates the gateway, supervisor, and relay child. OAuth access-token refresh
is handled through the credential file, including safe persistence of rotated
tokens.

`install` registers a hidden per-user Windows logon/watchdog task and immediately
starts the stack. The watchdog calls the idempotent `start` action every minute,
so a missing or unresponsive gateway or relay supervisor is restarted without another
login. `uninstall` stops the stack and removes that task.

`-BrowserRelay` remains an alias for older local scripts, but
`-EmbeddedFrontend` is the preferred name.

## Implemented behavior

- real account model discovery through the same authenticated ChatGPT browser,
  with the direct OAuth catalog retained only as a compatibility fallback
- frontend documents and bootstrap assets use Chromium's native request path;
  OAuth-backed short backend calls retain guarded `route.fetch()` plus
  `route.fulfill()` handling
- conversation POSTs use browser-native `route.continue()` so the official page
  receives the SSE stream as it arrives instead of waiting for Playwright to
  buffer the complete response
- the production launcher does not replace Node `ServerResponse.writeHead`,
  `write`, or `end`; its handler guard only observes rejected async listeners
- authenticated frontend state is cached with a single-flight refresh, and each
  assigned worker navigates to the home or requested conversation page before
  locating the prompt
- each generation refreshes the shared credential source directly without an
  additional real `/models` preflight; explicit `/v1/models` requests still use
  the real account catalog
- `auto` and explicit account model IDs
- a bounded cancellable page-worker pool (three workers by default); each
  worker owns independent DOM/model/capture state, while the same conversation
  key remains serialized and unrelated conversations run concurrently
- non-streaming Chat Completions and Responses
- a new history-disabled Web conversation for every fresh request
- a compact stateless/output-only API baseline; caller system/developer
  instructions remain later and authoritative (`GPTWEB_FIDELITY_MODE=chatgpt`
  restores the native conversational style)
- authenticated allocate/transfer/finalize uploads for local Files-backed
  Responses `input_file` content
- single-image generation and image editing with same-session asset resolution
  and base64 output
- incremental browser/network text is forwarded over bounded loopback NDJSON;
  Go translates it into standard Chat Completions or Responses SSE
- rendered text is read from the assistant message body rather than the whole
  frontend message container, so copy/feedback controls and invisible formatting
  do not become part of the API response
- stored text-only Responses continuation through `previous_response_id` is
  reconstructed from the persisted local response chain instead of depending
  on a history-disabled Web conversation remaining reloadable
- when a text-only browser response has no recoverable Web conversation ID, the
  state store records a local replay marker; attachment-bearing and `store=false`
  requests retain the existing Web continuation contract
- readiness fails when the embedded frontend is unavailable or cannot
  authenticate

On startup, `local.ps1` allows up to 60 seconds for transient model-probe and
composer-readiness failures to clear. A persistent failure prints only safe
status flags and the exact relay log path without printing credentials.
An unready bearer session is revalidated every 10 seconds, so a hot-rotated
`.codex\auth.json` is loaded without restarting the gateway. If startup observes
an actual ChatGPT 401, the launcher makes one bounded OAuth recovery attempt;
normal healthy starts do not force token rotation.
`status` reports the gateway, relay supervisor, and relay child separately.
Manual and scheduled `start` invocations share a named process lock, so the
one-minute watchdog cannot race an operator start, rebuild the binary twice, or
produce a false startup failure while another instance owns the listen port.

The relay keeps a bounded set of isolated worker slots and creates their pages
on demand. `GPTWEB_BROWSER_CONCURRENCY` controls the physical worker ceiling
(default `3`), `GPTWEB_BROWSER_STABLE_CONCURRENCY` controls healthy effective
capacity (default `2`), `GPTWEB_BROWSER_MIN_WARM_WORKERS` controls the idle warm
floor (default `1`), and `GPTWEB_BROWSER_IDLE_PAGE_SECONDS` retires extra pages
(default `60`). A hidden retry or one isolated counted upstream,
operation-timeout, or internal failure enters short throttled pacing. A second
terminal failure inside one minute shrinks effective capacity to
`GPTWEB_BROWSER_DEGRADED_CONCURRENCY` (default `1`). Throttled mode recovers
after a short cooldown and two successes; hard degradation uses the configured
long cooldown and recovery threshold.
`GPTWEB_BROWSER_MAX_QUEUE_DEPTH` defaults to eight waiting jobs per worker, and
`GPTWEB_BROWSER_MAX_BUFFERED_MIB` bounds retained request input (default `128`).
Requests continuing the same conversation never overlap, while independent
fresh conversations may use different workers. Queue or input-budget overflow
and queue expiry use HTTP 503 with `Retry-After`; operation expiry uses HTTP 504.
Cancellation retains the affected slot and key until page cleanup settles.
An empty home page is reused without a duplicate navigation, and fresh requests
skip the history-stability delay. Rich composer input uses one browser-native
text insertion and verifies the DOM, falling back to sequential keyboard events
when a frontend variant normalizes or rejects it. Text completion uses a bounded
progress contract: after a new assistant turn appears, the relay reads only its
rendered message body and treats either a native generation control or current
streaming DOM marker as active work. Inactive missing/empty turns use separate
45/30-second deadlines, active long generations retain the 210-second overall
bound, and pathological output is capped at 524,288 characters by default.

For `stream:true`, the relay forwards append-only rendered/network snapshots as
private loopback NDJSON while retaining only a 16-character rewrite tail. The Go
adapter translates each delta immediately to standard Chat Completions or
Responses SSE. Completion reconciles the committed prefix with the final
rendered body; a committed rewrite becomes a stream error instead of duplicated
text. `/healthz.relay_streaming` exposes aggregate accepted, chunk, character,
completed, failed, and aborted counters without response content.
Known temporary ChatGPT frontend failure notices are returned as HTTP 503 when
no successful conversation response was observed; they are never exposed as a
successful assistant message. The relay first allows a short grace period for
the official UI to recover the same turn on its own. If the notice remains
terminal, the relay atomically enters throttled mode, waits for short pacing,
closes the affected page, and transparently submits the request one more time on
a clean page. A second failure is returned as HTTP 503 with `Retry-After`; queue
pressure, unknown 5xx responses, timeouts, and image generation do not use this
post-submit retry.

`/healthz.reliability` exposes a bounded rolling availability window and the
adaptive controller state without request content or credentials. The default
target is 100 ppm (one failure in 10,000 outcomes), and `slo_met` is deliberately
`null` until all 10,000 samples exist. Invalid requests, caller cancellation,
and shutdown are excluded; completed operations and 5xx/timeout/overload
outcomes are counted. This measures the relay's controllable service envelope;
it does not assert an availability guarantee for the private Web upstream.
The exact ring buffer and automatic-retry counters are coalesced to a small
credential-free state file, fsynced, and atomically replaced. They survive
relay/machine restarts; malformed or inconsistent state is ignored instead of
blocking startup. Measurement history is restored exactly while admission
starts at configured stable capacity; a retry interrupted by process death is
reconciled as cancelled. No request,
response, conversation, header, account, or credential data is persisted.

The gateway-generated `X-Request-ID` is validated and carried over the loopback
relay request. `/healthz.active_operations` and structured relay retry/failure
events expose that same ID, allowing an operator to correlate both processes
without logging user content or browser identity material.

Authenticated `GET /diagnostics` performs an on-demand structural page, service
worker, and browser-target inspection for operator debugging. It reports element
attributes, counts, visibility, and text lengths only; `/healthz` remains a
non-blocking cached snapshot and performs no browser evaluation.
If the credential file contains a stale workspace/account ID, the relay retries
one model-auth probe with the same bearer and no account header. A successful
fallback is retained for subsequent browser requests and exposed only as the
credential-free `/healthz.account_header_mode` value.
`/healthz.authentication_mode` reports the active source; the standard local
configuration pins it to `bearer`, meaning `.codex\auth.json` is used only as
login material while all generation remains in ChatGPT Chat.

Route failures are bound to the generation operation owning the initiating page and are
returned immediately with credential-redacted diagnostics. Errors that happen
before the Send action may use the existing one-time browser recovery. After
Send, only the narrowly classified terminal `upstream_frontend_unavailable`
503 above may be replayed, exactly once; every other post-submit failure only
resets that worker page for the next request. Repeated pre-submit recovery
failures may request a full-context recycle once no other workers are active.
Because the Web transport has no idempotency contract, that one post-submit
retry can leave an unused duplicate Web conversation if the first attempt was
accepted but its response was never observable.

OAuth-backed route mediation preserves the frontend's existing
`oai-session-id`. When the frontend omits it, the relay supplies one stable ID
for the lifetime of that browser context; per-request session-ID replacement is
forbidden because it fragments native frontend state.

The supervisor does not proxy requests, intercept response writes, mutate
browser state, or initiate retries. It
observes only the credential-safe cached health snapshot. If a relay child exits
during an accepted request, that request fails; the supervisor restores service
for subsequent requests.

## Boundaries

This transport is not a challenge solver or Cloudflare bypass and does not copy
frontend integrity algorithms. UI selectors and private Web behavior can change
without notice, so run `doctor` after upgrades.

The current API compatibility layer supports text, base64/HTTPS image input,
local Files-backed Responses `input_file`, and single-image generation. It does
not expose audio generation, voice, Canvas, OpenAI-compatible tool-call objects,
embeddings, fine-tuning, audio, Realtime, or Assistants/vector-store APIs. Local
Conversations, Uploads, and Batches are gateway compatibility services and do
not alter this Web transport.

The credential file, `.env`, and Chrome profile are secrets. Do not commit or
share them. New Windows setup stores the profile under the user's local
application data directory; legacy in-tree profiles remain excluded from Git.
