# Project Status

Last updated: 2026-08-23 (Asia/Taipei)

This is the living engineering report for `gptweb2api`. Percentages are readiness estimates, not claims that ChatGPT Web's private protocol is stable or officially supported.

## 2026-08-23: browserless direct transport is the default path

The gateway now serves ordinary turns without launching any browser:

- `GPTWEB_TRANSPORT_MODE=auto` (default when a relay is configured) runs the direct Web transport first and switches to the browser relay only on bot-defense blocks (403/challenge), with a cooldown breaker so repeated challenges do not tax every request. `direct` never touches the relay; `browser` preserves legacy behavior.
- `LocalSentinel` performs the per-turn integrity round trip in-process: requirements/prepare fetch, SHA3-512 proof-of-work solving against server-issued difficulty bounds, and conduit acquisition via `/f/conversation/prepare`. Turnstile challenges are currently announced but not enforced for operator accounts; enforcement changes degrade to the relay fallback automatically.
- Live validation with operator-owned OAuth credentials: models catalog, streaming and non-streaming chat all return 200 through the pure HTTP path.
- Observed footprint: ~22 MB RSS for the whole gateway versus several hundred MB for a Chrome tab; six concurrent turns complete in parallel (~9 s wall clock).
- Oversized text (`LargeContextBackend`) now crosses the Web request ceiling with a fail-closed conversion: a conservative JSON-escaped wire estimate greater than 96 KiB becomes lossless, ordered JSONL in UTF-8-safe parts of at most 8 MiB. The complete document is capped at 32 MiB and generated parts share the Web limit of ten attachments with any existing attachments. System messages remain privileged inline; the current user request remains inline in full when possible or as UTF-8-safe head/tail anchors while the attachment retains the complete text. Continuation IDs and existing attachments are preserved, and any conversion that cannot maintain these invariants returns HTTP 413.
- Stream correctness: resumed segments replaying finished trees no longer duplicate output; post-DONE segments are metadata-only, and the decoder keeps a turn-wide emission ledger plus vocabulary-overlap replay detection as defense in depth.
- Browser-relay fallback got a memory diet: capped renderer processes/V8 heaps, disabled background services, and default blocking of images/media/fonts (`GPTWEB_BROWSER_ALLOW_HEAVY_ASSETS=1` restores old behavior).

## Summary

| Measure | Progress | Meaning |
|---|---:|---|
| Core MVP implementation | 99% | Text APIs, streaming, continuation, real model discovery, strict errors, operations, packaging, operator smoke tooling, and a versioned prepare-broker context are implemented. |
| Tests and observable verification | 99% | Unit/API tests, race detector, deterministic soak coverage, SDK clients, release cross-builds, broker credential-isolation tests, and container smoke tests pass in GitHub Actions. |
| Operator-owned Plus end-to-end validation | Standard surfaces validated; one explicit 1M route qualified | Real models, Chat streaming/non-streaming, image and file input, Responses storage/continuation, explicit models, and image generation/editing passed through the persistent embedded frontend. On 2026-08-24, `gpt-5.6-thinking` passed two consecutive estimated-1M marker runs; base `gpt-5.6` did not meet the repeatability bar. |
| Production readiness | 98% | Implemented API surfaces, OAuth refresh, readiness, official-SDK interoperability, durable state, and a per-user watchdog are validated; ChatGPT Web remains a private, changeable dependency and a tagged release remains. |

## Implemented surfaces

- Go HTTP/2 gateway plus a localhost-only official-frontend transport using operator-owned ChatGPT Web credentials.
- OAuth bearer plus `ChatGPT-Account-ID`, hot-reloadable credential files, and cookie-session fallback.
- `GET /v1/models` and `GET /v1/models/{model}` using the authenticated account's real model catalog.
- `POST /v1/chat/completions` text and base64/public-HTTPS image-input subset, streaming/non-streaming, fresh Web conversations by default, and local stored-completion CRUD/messages.
- `POST /v1/completions` legacy text compatibility, streaming and non-streaming.
- `POST /v1/responses` text, image, local Files-backed `input_file`, local Conversations, streaming, and bounded durable `previous_response_id` continuation across restarts.
- local Files, Conversations/items, Uploads, sequential JSONL Batches, stored Responses, `POST /v1/vision/analyze`, and single-result image generation/edit/variation routes.
- Modern ChatGPT Web v1 patch decoding, legacy snapshots, internal-tool filtering, and same-turn stream handoff/resume.
- Strict parameter contracts: harmless defaults are accepted; meaningful unsupported features are rejected with `type`, `param`, and `code`.
- No fabricated token usage, model availability, tools, structured output, remote Platform file semantics, or audio support; local Files, image input/generation/editing, and stored Responses are explicitly scoped.
- `/healthz`, `/readyz`, authenticated Prometheus-compatible `/metrics`, request IDs, JSON logs, startup validation, and graceful shutdown.
- Static non-root container, truthful OpenAPI 3.1 schema, official SDK matrix, and cross-platform release tooling.
- `gptweb2api-smoke`, a credential-safe operator client for liveness, readiness, real model catalog, Chat streaming/non-streaming, Responses streaming, and semantic continuation.
- `gptweb2api-context-smoke`, an opt-in fixed-seed qualification client that sends an estimated 1M-token low-entropy corpus to one explicit model, requires exact JSON recall of uniformly distributed markers, and emits only credential-safe hashes, counts, timing, model, HTTP, and result metadata.
- Versioned `prepare-context-v1` requirements-broker input containing only non-credential, request-scoped context derived faithfully by the gateway.
- Strict broker input minimization and response-header allowlisting; prompts, OAuth, cookies, account IDs, Origin, Referer, and User-Agent are not serialized to the broker.
- Optional localhost-only persistent embedded frontend using a local OAuth credential file, with no separate browser login and no generated or persisted challenge material.
- Browser-relay chat keeps ordinary page/conversation traffic on Chromium's native path, guards short OAuth-backed backend calls, schedules isolated pages through a bounded keyed worker pool, and returns only the stable completed assistant text.

## Verification

The current complete main tree has passed observable GitHub Actions checks for:

- `go test ./...`
- `go test -race ./...`
- `go vet ./...`
- OpenAPI JSON parsing and implemented-route alignment
- static binary build
- Docker image build and container health/readiness smoke tests
- Python `openai==2.52.0`
- Node `openai==7.3.0`
- Go `github.com/openai/openai-go/v3@v3.37.0`
- prepare-context construction for fresh and continuation requests
- broker request credential/prompt isolation
- broker input-header minimization and output-header allowlisting

### Release artifacts

The shared release script and tagged-release workflow build and checksum ten files:

- five `gptweb2api` server binaries
- five `gptweb2api-smoke` operator-client binaries
- Linux amd64/arm64
- macOS amd64/arm64
- Windows amd64

CI verifies artifact counts and every SHA-256 checksum before Docker packaging continues.

### Live-smoke fixture verification

The production handler chain plus deterministic backend verifies all eight smoke checks:

1. liveness
2. readiness
3. authenticated model catalog
4. Chat non-streaming exact-token echo
5. Chat streaming exact-token echo
6. Responses streaming exact-token echo
7. initial Responses continuation creation
8. semantic recall through `previous_response_id`

CI parses the generated JSON report and confirms that it does not contain the local API key, conversation ID, or assistant message ID. The smoke client also intentionally omits prompts, generated tokens, model responses, OAuth credentials, cookies, and raw upstream bodies.

### Long-context qualification

The standalone qualification command defaults to an estimated 1,000,000-token
corpus and 64 uniformly distributed markers. The estimate is explicitly a
whitespace heuristic, not an exact tokenizer count. It rejects `model=auto`,
posts one non-streaming `/v1/chat/completions` request, and succeeds only when
the explicit requested/resolved model returns the complete marker map in the
required JSON shape.

```powershell
$env:GPTWEB_CONTEXT_SMOKE_BASE_URL = 'http://127.0.0.1:8788'
$env:GPTWEB_CONTEXT_SMOKE_API_KEY = $env:GPTWEB_API_KEY
$env:GPTWEB_CONTEXT_SMOKE_MODEL = 'an-explicit-account-model'
go run ./cmd/gptweb2api-context-smoke
```

The report includes the fixed seed, corpus SHA-256/bytes, estimated-token method,
requested and resolved models, confirmed file-input mode/input/document bytes
and part count, marker hits/total, latency, HTTP status, result status, and
success. It excludes the API key, prompt, model response, and conversation/message
identifiers. Smaller deterministic `httptest` fixtures
verify success, recall mismatch, corpus determinism/marker distribution,
duplicate-key rejection, and report redaction without requiring upstream access.

On 2026-08-24, `gpt-5.6-thinking` passed the fixed estimated-1M qualification
twice consecutively at 64/64 markers, using one 6,010,650-byte JSONL file, in
32.7 s and 26.9 s. It also passed two consecutive 128K controls. Base
`gpt-5.6` is explicitly not qualified: despite one 1M pass, repeated 128K
controls recalled only 10/64 and 7/64 markers. These results qualify only the
observed account, explicit model, auto/fallback topology, corpus, and date. The
attachment mechanism does not enlarge or prove the private ChatGPT Web model's
native context window.

### Operator-owned upstream verification

A real operator-owned OAuth credential file produced these results through the
persistent embedded frontend and gateway:

- `/healthz` and `/readyz`: HTTP 200, including authenticated and embedded-transport readiness
- `/v1/models`: HTTP 200 with 17 real account model IDs
- Chat Completions non-streaming and streaming: HTTP 200
- Responses streaming, continuation creation, and semantic recall: HTTP 200
- explicit `gpt-5.3-instant`: HTTP 200 with the exact requested diagnostic text
- the complete eight-check live smoke report passed after scheduler, readiness, and persistence hardening
- Kali Bug-Bounty-Agents completed a real developer-role semantic smoke through `GptWebTaskExecutor`
- `/v1/images/generations`: HTTP 200 with one 350,362-byte valid image; official Python SDK live generation returned one valid 922,704-byte image
- `/v1/images/edits`: HTTP 200 from a real multipart PNG edit, returning one valid 957,506-byte image
- remote HTTPS image input: HTTP 200 with exact vision response through the SSRF-safe fetcher
- official Python SDK local File CRUD plus Responses `input_file`: HTTP 200 with exact file-content response
- default API-fidelity baseline: HTTP 200 with direct translation payload only (`Bonjour.`)
- stored Responses retrieve/delete/input-items and continuation survived a full gateway/embedded-frontend restart
- stopping the embedded frontend changed `/readyz` to HTTP 503 with `browser_transport_ready: false`

A successful browser turn from the same operator environment was observed to use:

1. `POST /backend-api/f/conversation/prepare` → HTTP 200 JSON
2. `POST /backend-api/f/conversation` → HTTP 200 SSE

The successful conversation request included short-lived Sentinel requirements/proof/Turnstile header names that were absent from the gateway's no-op requirements path. No header values, credentials, prompts, or response bodies were captured.

The prepare request was observed to contain 15 top-level fields. Only field names, types, collection sizes, and string lengths were recorded. The successful prepare response contained exactly `status` and a short-lived `conduit_token`; the conduit value was not captured. The evidence is recorded in `docs/research/chatgpt-conversation-prepare.md`.

The direct transport still supports a versioned, credential-free prepare context
for an optional operator-controlled broker. The embedded frontend is the
validated local path: the official page owns browser-only state, while the host
transport supplies OAuth authentication. The gateway does not generate, solve,
forge, log, persist, or replay challenge material.

### Deterministic soak coverage

The gateway verifies:

- 96 concurrent streaming Chat Completions requests, each with valid SSE chunks, `[DONE]`, and `X-Request-ID`.
- Mixed streaming/non-streaming requests without cross-talk or duplicate request IDs.

- 32 sequential Responses turns using `previous_response_id` without losing continuation state.
- The full soak suite passes under the Go race detector.

The local embedded-frontend pool was also exercised against the real account on
2026-08-13. A 12-request run at client concurrency 6 completed all operations,
distributed them evenly across the three workers, and ended with an empty queue
and zero consecutive worker failures. Sanitized exact-token checks passed for
Windows Chat Completions (6/6), Windows streaming Responses (6/6), Kali/WSL Chat
Completions (6/6), and Kali/WSL streaming Responses (3/3). A forced client
timeout recycled only its assigned page; all three workers returned ready and
the immediately following request succeeded.

Fourteen temporary draft validation PRs have been closed without merging marker files. CI caught a syntax error, test-module checksum setup issues, an incorrect smoke-check count, and a malformed test fixture before those changes were reported as complete.

## Current blockers

1. ChatGPT Web remains private and can change independently of this project.
2. The stable embedded-frontend path prioritizes correctness over token latency: browser output is returned only after the rendered final answer is stable.
3. Tools, structured output, audio, embeddings, Realtime, fine-tuning, remote Platform storage, and Assistants/vector stores are not implemented.
4. The persistent embedded frontend currently targets installed Chrome on Windows and uses UI selectors that require post-upgrade smoke testing; headed mode is required, but the validated launcher isolates it on a private Win32 desktop with no operator-visible window.
5. The deterministic 1M-estimate context qualification passes repeatably on the observed `gpt-5.6-thinking` route, but the base route's recall is not repeatable; upstream model-window and document-retrieval behavior remain outside the gateway's control.

## Next work queue

1. Re-run and archive the safe `gptweb2api-context-smoke` report after model or upstream file-processing changes; do not generalize one model/date to another.
2. Live-smoke the new vision, Conversations, Uploads, Batches, stored Chat, and variation surfaces against an operator-owned account.
3. Exercise the first tagged release and verify downloaded server/smoke artifacts on at least Windows and one additional operating system.
4. Research tools and structured output only where a faithful Web mapping exists.
5. Continue measuring memory, upstream account limits, and cross-page behavior under the bounded three-worker default before raising production concurrency further.

## Reporting format

Future updates should state completion percentages, commits, tests, observed verification, blockers, and the next concrete milestone.
