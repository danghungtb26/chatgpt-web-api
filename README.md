# gptweb2api

An OpenAI-compatible API gateway for ChatGPT Web with a **browserless direct
transport** — no Chrome, no Playwright, no headless browser farm. One small Go
binary serves chat, streaming, images, vision, files, and million-token
contexts over plain HTTPS using your own ChatGPT account credentials.

```
OpenAI SDK/client ──► gptweb2api (:8788) ──► chatgpt.com backend-api
                        ~22 MB RSS            pure HTTP/2 + SSE
```

## Highlights

- **Browserless by default** — the gateway performs ChatGPT Web's
  requirements/preparation round trip in-process (bootstrap proof,
  SHA3-512 proof-of-work solving, conduit acquisition). Observed footprint:
  ~22 MB RSS for the whole gateway versus hundreds of MB for a Chrome tab.
- **OpenAI-compatible surface** — `/v1/chat/completions` (streaming and
  non-streaming), `/v1/completions`, `/v1/responses` with durable
  `previous_response_id` continuation, `/v1/models`, `/v1/files`,
  `/v1/images/generations|edits|variations`, `/v1/vision/analyze`, uploads,
  conversations, stored chats, and JSONL batches.
- **Huge contexts** — prompts beyond the Web request ceiling are serialized
  losslessly to JSONL, split into ≤8 MiB part files, uploaded through the Web
  file-service, and attached to one compact wire message. Qualified live at an
  estimated 1,000,000 tokens with 64/64 marker recall (see
  [docs/DIRECT_TRANSPORT.md](docs/DIRECT_TRANSPORT.md)).
- **Images without a browser** — generation, edits, and variations ride the
  same direct transport; generated assets download through the same-origin
  estuary endpoint. Vision and image attachments use `image_asset_pointer`
  parts, up to 10 attachments per turn.
- **Automatic fallback** — if upstream bot-defense ever blocks the direct
  path, an optional local browser relay (Playwright + Chrome) takes over for
  the affected turns, with a cooldown breaker. `GPTWEB_TRANSPORT_MODE`
  selects `auto` (default), `direct`, or `browser`.
- **Production hygiene** — request IDs, JSON logs, Prometheus-compatible
  `/metrics`, `/healthz` + `/readyz`, graceful shutdown, credential-safe error
  taxonomy, hot-reloadable OAuth credential files with automatic refresh.

## Requirements

- A ChatGPT account with an OAuth credential file. The gateway reads the same
  `auth.json` written by [OpenAI Codex CLI](https://github.com/openai/codex)
  (`~/.codex/auth.json` by default) and refreshes tokens automatically.
- Go 1.24+ to build, or use the Dockerfile.
- Optional: Node 18+ and Chrome only if you want the browser-relay fallback.

## Quickstart

```bash
go build -o gptweb2api ./cmd/gptweb2api
cp .env.example .env          # set GPTWEB_API_KEY to your own secret
./gptweb2api
```

Then:

```bash
curl http://127.0.0.1:8788/v1/chat/completions \
  -H "Authorization: Bearer $GPTWEB_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"auto","messages":[{"role":"user","content":"Hello!"}]}'
```

Any OpenAI SDK works — point `base_url` at `http://127.0.0.1:8788/v1` and set
`api_key` to the value of `GPTWEB_API_KEY`.

### Docker

```bash
docker build -t gptweb2api .
docker run -p 8788:8788 -v ~/.codex:/root/.codex:ro \
  -e GPTWEB_API_KEY=change-me gptweb2api
```

## Configuration

All configuration comes from environment variables (`.env` is loaded
automatically; see [.env.example](.env.example) for the full annotated list).

| Variable | Default | Meaning |
|---|---|---|
| `GPTWEB_LISTEN` | `127.0.0.1:8787` | Listen address |
| `GPTWEB_API_KEY` | — | Bearer key clients must present |
| `GPTWEB_OAUTH_TOKEN_FILE` | — | OAuth credential JSON (`auth.json`) |
| `GPTWEB_TRANSPORT_MODE` | `auto` | `auto` / `direct` / `browser` |
| `GPTWEB_STREAM_MAX_HANDOFFS` | `64` | Resumed-segment budget per turn |
| `GPTWEB_TIMEOUT_SECONDS` | `180` | Upstream connect/header timeout |
| `GPTWEB_BROWSER_RELAY_URL` | — | Enable the browser-relay fallback |
| `GPTWEB_FIDELITY_MODE` | `api` | `api` adds a stateless output-only baseline prompt |

## How it works

A conversation turn performs the same short-lived integrity dance a real Web
client performs — requirements fetch, proof-of-work solve, conduit
preparation — and then streams the same v1 JSON-patch SSE the browser
receives, including resumed segments. Long answers are segmented upstream;
the gateway reconciles replays against a turn-wide emission ledger so output
is delivered exactly once, in order, without truncation.

Oversized prompts travel as file attachments; generated images and uploads
come back through the file-service. The full protocol notes, live
qualification numbers, and debugging tools are documented in
[docs/DIRECT_TRANSPORT.md](docs/DIRECT_TRANSPORT.md),
[docs/PROJECT_STATUS.md](docs/PROJECT_STATUS.md), and
[docs/API_COMPATIBILITY.md](docs/API_COMPATIBILITY.md).

## Debugging tools

- `cmd/gptwebprobe` — sanitized live checks of the direct transport,
  file-upload protocol, and gateway end-to-end path.
- `cmd/gptweb2api-smoke` — credential-safe operator smoke client.
- `cmd/gptweb2api-context-smoke` — deterministic large-context marker-recall
  qualification.
- `GPTWEB_DEBUG_WIRE=1` — per-turn integrity and stream diagnostics.

## Project layout

```
cmd/gptweb2api               gateway entry point
cmd/gptweb2api-smoke         operator smoke client
cmd/gptweb2api-context-smoke large-context qualification CLI
cmd/gptwebprobe              live transport probe
internal/chatgpt             Web transport: sentinel, SSE, uploads, images
internal/openai              OpenAI-compatible HTTP surface and stores
internal/config              environment configuration
tools/browser-relay          optional Playwright/Chrome fallback relay
docs/                        protocol notes, status, compatibility
```

## Disclaimer

This project talks to ChatGPT Web's private, undocumented interface using
**your own account** and is not affiliated with or endorsed by OpenAI. The
private interface can change at any time; nothing here bypasses account
limits or grants access you do not already have. Use it for personal
automation at your own risk and in accordance with the terms that apply to
your account.

## License

[MIT](LICENSE)
