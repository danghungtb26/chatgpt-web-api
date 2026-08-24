# Direct Transport (Browserless)

Last updated: 2026-08-23 (Asia/Taipei)

The gateway can serve ordinary turns entirely over plain HTTPS, with no Chrome,
no Playwright, and no Node process. This is now the default path.

## How a turn works

1. **Requirements** — `POST /backend-api/sentinel/chat-requirements/prepare`
   with an OAuth bearer plus `OAI-Device-Id`, `OAI-Language`, and a bootstrap
   proof (`gAAAAAC…`) whose SHA3-512 digest satisfies difficulty `"0"`. The
   classic single-shot `/sentinel/chat-requirements` endpoint is tried as a
   fallback when the prepare variant is rejected.
2. **Proof-of-work** — when the response demands proof, the gateway solves it
   locally: an 18-field browser-fingerprint array is JSON-encoded, base64'd,
   hashed together with the seed (SHA3-512), and searched until the hex digest
   prefix is lexicographically at or below the issued difficulty. Observed
   difficulties solve in tens of milliseconds.
3. **Conduit** — `POST /backend-api/f/conversation/prepare` returns a short
   lived `conduit_token` sent as `X-Conduit-Token`. Preflight failure is
   non-fatal; the stream proceeds on integrity headers alone.
4. **Conversation** — `POST /backend-api/f/conversation` streams the same v1
   patch SSE frames the browser receives, including resumed segments via
   `/f/conversation/resume`.

Turnstile challenges are announced by the requirements response but are not
currently enforced for normal authenticated turns; the header is simply omitted.
If enforcement ever activates, affected turns fail with 403 and the fallback
chain hands them to the browser relay automatically.

## Configuration

```bash
GPTWEB_TRANSPORT_MODE=auto      # auto | direct | browser (default auto)
```

| Mode | Behavior |
|---|---|
| `auto` | Direct first; browser relay only on 403/challenge blocks. A cooldown breaker keeps later turns on whichever transport works. |
| `direct` | Never touch the relay, even if configured. |
| `browser` | Legacy behavior: every turn goes through the relay. |

Relevant extras:

- `GPTWEB_STREAM_MAX_HANDOFFS` — resumed-segment budget per turn (default 64).
- `GPTWEB_USER_AGENT` — defaults to a current desktop Chrome string; the value
  participates in proof fingerprints and risk scoring, so keep it realistic.

## Large context

ChatGPT Web rejects individual conversation requests beyond roughly 150–200 KiB
and also caps accumulated conversation size. `LargeContextBackend` therefore
plans an attachment conversion when its conservative estimate of the
conversation message payload is **greater than 96 KiB**. Exactly 96 KiB stays
inline. The estimate includes JSON string escaping and fixed message/payload
overhead; it is a wire-byte estimate, not a token count.

The conversion has these invariants:

1. Every input message is serialized losslessly as versioned JSONL: one header
   record followed by records containing message index, role, and complete text.
   Reassembling the uploaded parts reproduces that exact UTF-8 JSONL document.
2. Each UTF-8-safe file part is at most 8 MiB. The complete serialized document
   is capped at 32 MiB and the Web request is capped at ten total attachments.
   Existing attachments are preserved and reduce the number of context parts
   available from that shared limit.
3. Parts upload through the Web file-service:
   `POST /backend-api/files` (`use_case: "multimodal"`) → Azure blob `PUT` with
   `x-ms-blob-type: BlockBlob` → `POST /files/{id}/uploaded`.
4. Non-empty system messages remain inline with their privileged role. The new
   wire user message contains the actual current user request in full when it
   fits the compact budget; when it is itself too large, UTF-8-safe head and
   tail excerpts remain inline as retrieval anchors and the JSONL retains the
   complete user message.
   Exhaustive extraction/counting/comparison tasks are explicitly directed to
   scan every byte of the `.jsonl` attachment with data analysis instead of
   relying on semantic-search snippets.
5. Conversation and parent-message continuation identifiers are carried
   through unchanged. Existing attachments no longer disable the conversion;
   generated context files are appended after them.

Unsafe conversion fails closed with HTTP 413. Examples include an oversized
request with no final non-empty user message, a request ending in an assistant
message, a JSONL document over 32 MiB, insufficient attachment slots, system
instructions plus the compact pointer still exceeding the wire budget, or a
selected transport without a usable document uploader. For this path only,
`model=auto` is pinned to `gpt-5.6`, which maps to the explicit GPT-5.6 Sol
catalog route; `GPTWEB_LONG_CONTEXT_AUTO_MODEL` can override it. Normal-sized
automatic routing is unchanged. The gateway does not
silently demote system instructions, discard turns, or fall back to the original
oversized wire request.

The selected oversized route is exposed as `X-GPTWeb-Context-Model`. Direct
SSE parsing reports observed internal tool names as
`X-GPTWeb-Tools-Used`/`gptweb.tools_used`, never code, arguments, output, paths,
or upstream IDs. A qualification can therefore require `python` evidence in
addition to exact semantic recall.

This transport solves a Web request-envelope limit only. It neither uses an
exact tokenizer nor guarantees that a selected ChatGPT Web model exposes a 1M
context window or recalls every part of an uploaded document.

### Live qualification

Use the deterministic marker-recall CLI with one explicit account model; `auto`
is intentionally refused:

```powershell
$env:GPTWEB_TRANSPORT_MODE = 'direct'
$env:GPTWEB_CONTEXT_SMOKE_BASE_URL = 'http://127.0.0.1:8788'
$env:GPTWEB_CONTEXT_SMOKE_API_KEY = $env:GPTWEB_API_KEY
$env:GPTWEB_CONTEXT_SMOKE_MODEL = 'an-explicit-account-model'
go run ./cmd/gptweb2api-context-smoke
```

Its default target is an estimated 1,000,000 whitespace tokens with 64 uniformly
distributed markers. The safe JSON report contains hashes, corpus/context
sizes, confirmed file-input mode and part count, model IDs, marker score,
latency, and HTTP/result status, but never credentials, the prompt, model output,
or conversation IDs.

Operator-owned results on 2026-08-24: `gpt-5.6-thinking` passed two consecutive
estimated-1M runs at 64/64 markers (one 6,010,650-byte JSONL file; 32.7 s and
26.9 s) plus two consecutive 128K controls. `gpt-5.6` is not qualified for this
workload: one 1M pass was followed by repeated 128K results of 10/64 and 7/64.
This is evidence only for the observed account/model/transport and date, not a
permanent model-window guarantee.

## Footprint

| Path | RAM | Concurrency |
|---|---|---|
| Direct | ~22 MB RSS whole-gateway | bounded only by upstream account limits |
| Browser relay | hundreds of MB per Chrome instance | worker pool (default 2–3) |

Six concurrent direct turns complete in parallel (~9 s wall clock on the
operator test laptop).

## Debugging

- `GPTWEB_DEBUG_WIRE=1` logs per-turn integrity steps and emitted text events.
- `GPTWEB_DEBUG_SSE_FILE=<path>` dumps the raw first-response SSE stream.
- `cmd/gptwebprobe` runs sanitized live checks:
  - default: sentinel/prepare/conversation round trip
  - `GPTWEB_PROBE_USE_GATEWAY=1`: drives the real production transport
  - `GPTWEB_PROBE_UPLOAD=<file>`: exercises the file-upload protocol
  - `GPTWEB_PROBE_EXTRA_HEADERS="K:V,K:V"`: reproduces gateway-shaped requests

## Images and attachments (all browserless)

- **Generation** (`POST /v1/images/generations`): the prompt rides a
  persistent conversation turn (temporary chats lack the image tool); the
  stream's asset pointers are captured by the SSE decoder and the newest one
  downloads through `/backend-api/files/download` → the same-origin signed
  estuary URL fetched with the account session. Verified live: valid PNG.
- **Edit / variation** (`/v1/images/edits`, `/v1/images/variations`): input
  images upload through the file-service (`multimodal` use case, correct
  Content-Type on the blob PUT) and ride the turn as `image_asset_pointer`
  content parts with `multimodal_text` message content. Verified live:
  "change the red circle to blue" produced the blue-circle image.
- **Vision** (`/v1/vision/analyze`, image parts in chat completions): same
  attachment path; the model correctly described an uploaded image.
- Up to **10 attachments per turn** (documents and images combined) match the
  official composer limit; the gateway rejects the eleventh with a clear
  error.

## Known limitations

- If the upstream starts enforcing Turnstile for this account class, direct
  turns fail closed into the relay fallback; there is no local Turnstile solver.
- Extremely large uniform documents may miss needles during retrieval even
  though delivery succeeded; successful upload is not proof of model recall or
  of a particular context-window size.
