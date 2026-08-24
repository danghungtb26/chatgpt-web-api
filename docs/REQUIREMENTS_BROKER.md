# Requirements Broker Contract

Last updated: 2026-08-01 (Asia/Taipei)

The normal ChatGPT Web flow observed from an operator-owned browser performs `POST /backend-api/f/conversation/prepare` before `POST /backend-api/f/conversation`. The core gateway remains browserless and does not generate, solve, forge, log, persist, or replay Sentinel, proof, Turnstile, or other challenge material.

An optional operator-controlled broker can use its own legitimate browser/session environment to obtain current request-scoped state. The gateway sends the broker no ChatGPT OAuth token, cookie, account ID, prompt, message content, generated response, or local OpenAI-compatible API key.

## Configuration

```bash
GPTWEB_REQUIREMENTS_BROKER=http://127.0.0.1:8790/headers
GPTWEB_REQUIREMENTS_BROKER_KEY=local-broker-key
```

The broker should be bound to localhost or a trusted private network. The broker key authenticates the gateway to the broker and is unrelated to ChatGPT credentials.

## Gateway request

The gateway sends an HTTP POST with JSON and, when configured, this local authentication header:

```http
Authorization: Bearer <GPTWEB_REQUIREMENTS_BROKER_KEY>
Content-Type: application/json
```

Example body:

```json
{
  "contract_version": "prepare-context-v1",
  "base_url": "https://chatgpt.com",
  "model": "gpt-5.5-wm",
  "headers": {
    "Oai-Device-Id": "<request-scoped value>",
    "Oai-Language": "zh-TW",
    "Oai-Session-Id": "<request-scoped value>",
    "X-Oai-Turn-Trace-Id": "<request-scoped value>"
  },
  "prepare_context": {
    "action": "next",
    "client_contextual_info": {
      "app_name": "chatgpt.com"
    },
    "client_prepare_state": "none",
    "conversation_mode": {
      "kind": "primary_assistant"
    },
    "model": "gpt-5.5-wm",
    "parent_message_id": "client-created-root",
    "supported_encodings": ["v1"],
    "supports_buffering": true,
    "system_hints": [],
    "timezone": "Asia/Taipei",
    "timezone_offset_min": -480
  }
}
```

For continuation requests, `prepare_context` also includes `conversation_id` and uses the actual parent assistant message ID.

`prepare_context` is deliberately not advertised as a complete browser wire payload. The observed browser payload also contained browser-owned fields such as `client_prepare_dispatch`, `client_prepare_source`, web-push capability state, and `local_function_names`. Their current values have not been established well enough for the gateway to synthesize them. A legitimate browser/helper should supply its own current values rather than accepting guessed constants from the gateway.

## Broker input minimization

Only these gateway-generated header values may be serialized into the broker JSON request:

- `OAI-Client-Build-Number`
- `OAI-Client-Version`
- `OAI-Device-Id`
- `OAI-Language`
- `OAI-Session-Id`
- `X-OAI-Turn-Trace-Id`

Other headers are removed before serialization. In particular, the broker never receives the gateway's ChatGPT `Authorization`, `Cookie`, `ChatGPT-Account-ID`, `Origin`, `Referer`, or `User-Agent` values.

## Broker response

The broker returns JSON:

```json
{
  "headers": {
    "x-conduit-token": "<short-lived value>",
    "openai-sentinel-chat-requirements-token": "<short-lived value>"
  }
}
```

The gateway accepts only these response header names:

- `OpenAI-Sentinel-Chat-Requirements-Prepare-Token`
- `OpenAI-Sentinel-Chat-Requirements-Token`
- `OpenAI-Sentinel-Proof-Token`
- `OpenAI-Sentinel-Turnstile-Token`
- `X-Conduit-Token`
- `X-OAI-Is-Client-Observation`
- `X-OAI-Is-Pending-Updates`
- `X-OpenAI-Target-Path`
- `X-OpenAI-Target-Route`

Header names are matched case-insensitively. Empty values are skipped.

## Security enforcement

The gateway rejects:

- any response header outside the allowlist
- attempts to replace `Authorization`, `Cookie`, account, device, or session headers
- more than 16 returned headers
- a header value larger than 64 KiB
- header values containing CR or LF
- a broker response larger than 128 KiB

A non-2xx broker response is reported only as `requirements broker HTTP <status>`. Its body is discarded and never copied into the API error because it could contain short-lived material or implementation details.

Returned values are applied only to the current upstream conversation request. The gateway does not cache, log, expose, or persist them.

## Security boundary

This contract is an integration boundary, not a challenge bypass implementation. The repository does not provide code to solve Turnstile, calculate proof tokens, forge attestation, imitate browser TLS fingerprints, or harvest another user's browser session. The broker must operate with state legitimately controlled by the same operator running the gateway.
