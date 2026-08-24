# Observed ChatGPT Web Conversation Prepare Flow

Last updated: 2026-08-01 (Asia/Taipei)

This note records an operator-observed successful ChatGPT Web request flow. It intentionally contains endpoint order, status codes, content types, header names, JSON field names, value types, collection sizes, and string lengths only. It does not contain cookies, OAuth credentials, Sentinel values, conduit values, prompts, model output, or raw request/response bodies.

## Observed sequence

A successful browser turn used this order:

1. `POST /backend-api/f/conversation/prepare` → HTTP 200, `application/json`
2. `POST /backend-api/f/conversation` → HTTP 200, `text/event-stream`
3. A later `POST /backend-api/f/conversation/prepare` → HTTP 200

The prepare and conversation calls shared normal Web-client state such as an authorization header, device/session identifiers, client version/build identifiers, a turn trace ID, conduit state, and target route/path names.

## Headers present on the successful prepare request

- `authorization`
- `content-type`
- `oai-client-build-number`
- `oai-client-version`
- `oai-device-id`
- `oai-language`
- `oai-session-id`
- `x-conduit-token`
- `x-oai-is-client-observation`
- `x-oai-is-pending-updates`
- `x-oai-turn-trace-id`
- `x-openai-target-path`
- `x-openai-target-route`

## Additional headers present on the successful conversation request

- `accept`
- `oai-echo-logs`
- `oai-telemetry`
- `openai-sentinel-chat-requirements-token`
- `openai-sentinel-proof-token`
- `openai-sentinel-turnstile-token`

The successful conversation response included `x-conduit-token`, `x-oai-is-receipt`, `x-oai-is-update`, and `x-oai-request-id` header names.

## Observed prepare request JSON shape

The observed request was an existing-conversation turn because both conversation and parent-message identifiers were present. Values were not collected.

| Field | Observed shape |
|---|---|
| `action` | string, length 4 |
| `client_contextual_info` | object, 3 fields |
| `client_contextual_info.app_name` | string, length 11 |
| `client_contextual_info.has_web_push_capabilities` | boolean |
| `client_contextual_info.web_push_notification_permission` | string, length 7 |
| `client_prepare_dispatch` | string, length 9 |
| `client_prepare_source` | string, length 14 |
| `client_prepare_state` | string, length 4 |
| `conversation_id` | string, length 36 |
| `conversation_mode` | object, 1 field |
| `conversation_mode.kind` | string, length 17 |
| `local_function_names` | array, length 1; sampled item was a string of length 22 |
| `model` | string, length 7 |
| `parent_message_id` | string, length 36 |
| `supported_encodings` | array, length 1; sampled item was a string of length 2 |
| `supports_buffering` | boolean |
| `system_hints` | empty array |
| `timezone` | string, length 11 |
| `timezone_offset_min` | integer number |

## Observed prepare response JSON shape

The successful HTTP 200 response contained exactly two top-level fields:

| Field | Observed shape |
|---|---|
| `conduit_token` | string, length 350 |
| `status` | string, length 2 |

The conduit value was not captured. Its presence and length confirm that prepare returns short-lived request state rather than a reusable account credential.

## Engineering conclusion

The operator test established that authenticated model discovery can succeed while a direct conversation request without a requirements provider receives HTTP 403. The successful browser flow separately performs a prepare request and then supplies short-lived Sentinel-related headers to the conversation request.

The gateway now exposes a versioned `prepare-context-v1` broker input containing only values it can derive faithfully: model, action, parent/conversation identifiers, timezone, buffering/encoding capability, and request-scoped non-credential Web identifiers. It does not send prompts, messages, OAuth, cookies, account IDs, or token values to the broker.

The gateway intentionally does not synthesize the observed browser-owned `client_prepare_dispatch`, `client_prepare_source`, web-push state, or `local_function_names` values because only their shapes are known. A legitimate browser/helper must use its own current application state for those fields.

The core gateway must not generate, solve, forge, log, persist, or replay proof/Turnstile material. A broker may return only the allowlisted short-lived headers documented in `docs/REQUIREMENTS_BROKER.md`.

## Remaining live validation

The next operator-owned test is to connect a legitimate browser/session-backed broker implementation to the versioned context contract and re-run `gptweb2api-smoke`. No token values or credentials should be pasted into chat, issues, logs, or diagnostic reports.
