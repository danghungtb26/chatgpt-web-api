# Official SDK Compatibility

Last updated: 2026-08-01 (Asia/Taipei)

The compatibility job starts a deterministic backend behind the same production `openai.Handler`, request-contract middleware, streaming implementation, continuation cache, request logging, and operations wrapper used by the gateway. It does not contact ChatGPT and does not weaken the production API contract.

## Verified versions

| Language | Official package | Verified version | Runtime |
|---|---|---:|---:|
| Python | `openai` | `2.52.0` | Python 3.13 |
| Node.js | `openai` | `7.3.0` | Node.js 24 |
| Go | `github.com/openai/openai-go/v3` | `v3.37.0` | Go 1.23 |

These are pinned compatibility fixtures, not claims that every older or future SDK release will behave identically.

## Verified surfaces

Python and Node.js verify:

- `models.list`
- `models.retrieve`
- Chat Completions non-streaming
- Chat Completions streaming
- Responses non-streaming and `output_text`
- Responses `previous_response_id`
- Responses retrieve, delete, and input-item listing for locally stored responses
- Responses streaming with `response.output_text.delta`
- Image generation/edit requests and base64 response parsing
- Files create/retrieve/list/content/delete and Responses `input_file`

Go verifies:

- Chat Completions non-streaming
- Chat Completions streaming
- Responses non-streaming and `OutputText()`
- Responses `PreviousResponseID`
- Responses streaming
- Image generation/edit requests and base64 response parsing
- Files create/retrieve/list/content/delete

The Go model-list API is not currently part of the smoke program; the model endpoints themselves are covered by gateway API tests and by the Python/Node official SDKs.

## Not implied by this matrix

A successful SDK smoke test does not imply support for every API feature exposed by that SDK. The strict compatibility contract still explicitly rejects unsupported tools, structured outputs, audio, background Responses, remote Platform storage semantics, sampling controls, and token accounting. Files are local gateway objects, not OpenAI Platform cloud storage.

The SDK fixture proves that the implemented text subset is parsed and streamed correctly by official clients. Live ChatGPT Web authentication and upstream behavior require a separate operator-owned account smoke test.

## Running locally

Start the deterministic fixture:

```bash
go run ./test/sdkfixture
```

Then run any smoke client:

```bash
python -m pip install -r test/sdk/python/requirements.txt
python test/sdk/python/smoke.py

npm install --prefix test/sdk/node --ignore-scripts
node test/sdk/node/smoke.mjs

cd test/sdk/go
go mod tidy
go run .
```

The fixture listens on `127.0.0.1:18788` and uses the local key `sdk-fixture-key`. Override `SDK_BASE_URL`, `SDK_API_KEY`, or `SDK_FIXTURE_LISTEN` when required.
