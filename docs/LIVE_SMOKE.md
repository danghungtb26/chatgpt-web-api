# Operator-Owned Live Smoke Test

Last updated: 2026-08-01 (Asia/Taipei)

`gptweb2api-smoke` validates a running local gateway without reading ChatGPT OAuth tokens, cookies, credential files, or requirements state. The gateway process owns those inputs; the smoke client only calls the local OpenAI-compatible HTTP surface.

## Checks

The smoke client performs these checks in order:

1. `GET /healthz`
2. `GET /readyz`
3. authenticated `GET /v1/models`
4. Chat Completions non-streaming exact-token echo
5. Chat Completions streaming exact-token echo
6. Responses streaming exact-token echo
7. initial Responses creation for continuation
8. semantic recall through `previous_response_id`

It exits with code 0 only when all eight checks pass.

## Run

Start the gateway with an operator-controlled authentication source, then run:

```bash
export GPTWEB_SMOKE_BASE_URL='http://127.0.0.1:8787'
export GPTWEB_SMOKE_API_KEY="$GPTWEB_API_KEY"
go run ./cmd/gptweb2api-smoke
```

A downloaded release binary can be used instead:

```bash
./gptweb2api-smoke_<version>_<os>_<arch>
```

Optional settings:

```bash
# Require a specific model from the authenticated account catalog.
export GPTWEB_SMOKE_MODEL='gpt-5.6-thinking'

# Overall HTTP/context timeout. Default: 120 seconds.
export GPTWEB_SMOKE_TIMEOUT_SECONDS=180
```

When `GPTWEB_SMOKE_MODEL` is unset, the client selects the first non-`auto` model in the real account catalog and uses `auto` only when no other catalog item exists.

## Output

The client prints one JSON report. It includes:

- overall success
- sanitized local base URL
- selected model ID
- check names
- HTTP status
- duration
- `X-Request-ID`
- bounded error type/code/message when a check fails

It does not print:

- the generated random smoke tokens
- prompts or model responses
- the local API key
- ChatGPT OAuth credentials
- cookies
- account IDs
- conversation/message IDs
- raw upstream response bodies

Example shape:

```json
{
  "ok": true,
  "base_url": "http://127.0.0.1:8787",
  "model": "gpt-5.6-thinking",
  "duration_ms": 8421,
  "checks": [
    {
      "name": "models",
      "ok": true,
      "status": 200,
      "request_id": "req_..."
    }
  ]
}
```

## Interpreting failures

- `readiness` failure: no authentication source was configured in the gateway process.
- `models` authentication/forbidden failure: credential or current Web requirements state is not accepted.
- exact-token `semantic_mismatch`: HTTP and stream parsing worked, but the selected model did not follow the deterministic echo instruction.
- continuation recall mismatch: the first Response succeeded, but the server-side conversation continuation did not preserve the remembered token.
- local `rate_limit_error`: adjust the optional gateway-local concurrency/rate settings or retry later.

The report is designed to be shareable for debugging, but operators should still review it before posting because the selected model ID and local host/port are included.
