# Long-context qualification CLI

`gptweb2api-context-smoke` is an operator-owned, opt-in behavioral
qualification for a running gateway. Version 2 is designed to reject a system
that retrieves only a few convenient document chunks and then claims that it
read the complete input.

The default workload contains:

- a fresh 256-bit cryptographic seed on every invocation;
- 256 opaque logical keys;
- two independently derived literal shares, `a` and `b`, for every key;
- 512 uniformly spaced corpus strata, with exactly one share in each stratum;
- each `a` share in the first half and its matching `b` share in the
  corresponding stratum of the second half; and
- a strict JSON response containing every key and both exact shares, with no
  duplicate, missing, incorrect, or extra fields.

A key counts as a hit only when both of its shares are exact. A passing run
requires 256/256 keys and 512/512 shares by default. This is substantially
harder for shallow top-K retrieval than the v1 single-marker workload, while
remaining deterministic when its seed is recorded.

The corpus size is a whitespace-token estimate, not an authoritative model
token count. A pass is evidence for this gateway, account, route, transport,
seed, and point in time. It is not proof that the filler text was semantically
read, proof of a native 1M-token model window, or a permanent upstream
guarantee. An exhaustive retrieval system that returns every tested share can
still pass; the suite is intended to falsify shallow or position-biased
retrieval, not identify an upstream implementation mechanism.

No v2 live 1M result is claimed by this document. Results from the older v1
64-marker workload are not directly comparable to v2 reports.

## Run

```powershell
$env:GPTWEB_CONTEXT_SMOKE_BASE_URL = 'http://127.0.0.1:8788'
$env:GPTWEB_CONTEXT_SMOKE_API_KEY = $env:GPTWEB_API_KEY
$env:GPTWEB_CONTEXT_SMOKE_MODEL = 'gpt-5.6-thinking'
go run ./cmd/gptweb2api-context-smoke
```

To qualify the gateway's long-context model pin rather than select a route in
the CLI, use:

```powershell
$env:GPTWEB_CONTEXT_SMOKE_MODEL = 'auto'
go run ./cmd/gptweb2api-context-smoke
```

`auto` is accepted as the requested model, but a successful response must
still expose a safe, concrete `resolved_model`; `auto` is never accepted as the
resolved value. The report also records `context_model` when supplied by
`X-GPTWeb-Context-Model`.

The CLI writes exactly one credential-safe JSON report to stdout and exits
nonzero on configuration, transport, HTTP, telemetry, format, or recall
failure. It never reports the API key, prompt, model response, or
conversation/message identifiers. The seed is intentionally reported so the
workload can be reproduced; do not place a credential or other secret in the
seed variable.

## Configuration

Connection and route selection:

| Variable | Default | Requirement |
|---|---:|---|
| `GPTWEB_CONTEXT_SMOKE_BASE_URL` | `http://127.0.0.1:8788` | absolute HTTP(S) gateway URL |
| `GPTWEB_CONTEXT_SMOKE_API_KEY` | empty | set when the gateway requires bearer authentication |
| `GPTWEB_CONTEXT_SMOKE_MODEL` | none | required safe model ID or `auto` |

Workload controls:

| Variable | Default | Range / meaning |
|---|---:|---|
| `GPTWEB_CONTEXT_SMOKE_ESTIMATED_TOKENS` | `1000000` | 1,024-4,000,000 heuristic corpus tokens |
| `GPTWEB_CONTEXT_SMOKE_MARKERS` | `256` | 32-512 logical keys; v2 creates twice this many shares and strata |
| `GPTWEB_CONTEXT_SMOKE_SEED` | fresh crypto-random value | optional 8-128 character reproducibility seed using letters, digits, `.`, `_`, `:`, or `-` |
| `GPTWEB_CONTEXT_SMOKE_TIMEOUT_SECONDS` | `600` | 1-3,600 seconds |
| `GPTWEB_CONTEXT_SMOKE_REQUIRE_PYTHON_TOOL` | `true` | boolean; require observed `python` full-scan evidence |

Twice the configured logical-key count must fit within the estimated-token
target so every share has a distinct stratum. The legacy variable name
`MARKERS` is retained for operator scripts, but in report version 2 its value
means logical keys, not single-value v1 markers. `marker_total` and
`marker_hits` remain compatibility aliases for `logical_key_total` and
`logical_key_hits`.

For an exact rerun, copy the reported seed:

```powershell
$env:GPTWEB_CONTEXT_SMOKE_SEED = '<seed from the prior JSON report>'
go run ./cmd/gptweb2api-context-smoke
```

## Transport and full-scan evidence

The qualifier requires the successful gateway response to confirm
`context_mode: "file-input"`, context input/document byte counts at least as
large as the corpus, and one to ten context parts. It records the selected
long-context route from `X-GPTWeb-Context-Model` and a normalized, deduplicated
`tools_used` list from `X-GPTWeb-Tools-Used`.

By default, exact recall is necessary but not sufficient: `tools_used` must
also contain `python`. This is structural evidence that the direct SSE route
observed the data-analysis tool requested for a whole-file scan. If a browser
relay cannot expose tool telemetry, an operator may explicitly weaken this
condition:

```powershell
$env:GPTWEB_CONTEXT_SMOKE_REQUIRE_PYTHON_TOOL = 'false'
go run ./cmd/gptweb2api-context-smoke
```

The report then states `python_tool_required: false`. Turning this off does not
relax any JSON or recall requirement; it only removes the independent tool-use
evidence. With the default enabled, exact recall without `python` fails with
`failure_code: "full_scan_tool_unconfirmed"`.

For an unambiguous direct-transport run, start the gateway with
`GPTWEB_TRANSPORT_MODE=direct`. In `auto` transport mode, the report applies to
whichever configured transport served the request.

## Safe grader report

In addition to seed, corpus SHA-256/bytes, estimated tokens,
requested/resolved/context models, context transport, latency, HTTP status,
status, failure code, and success, v2 reports only aggregate recall metrics:

- logical-key and share hits/totals, including separate `a` and `b` hits;
- `strata_total` (512 at defaults);
- 32 position-bin totals/hits, bins with any hit, and complete bins;
- head, middle, and tail share hits/totals; and
- the longest consecutive run of missing share strata.

The report never copies a logical-key ID or share value. Clustered bin/region
misses can support a retrieval-like failure hypothesis, but the CLI does not
claim to know the upstream mechanism.

For format failures it also reports only the model-output byte count, SHA-256,
and a fixed local parser error code. These fields make repeated formatting or
truncation failures distinguishable without recording any response content.

`estimated_tokens_exact` is always `false`, and `token_estimate_method`
explicitly identifies the whitespace heuristic.

## Repeatable local calibration

Run the package tests without contacting a live gateway:

```powershell
go test -count=1 ./cmd/gptweb2api-context-smoke
```

The fixtures verify that a complete reader passes and that the deterministic
grader rejects seed-ranked top-K subsets (8, 32, and 64 shares), head-and-tail
only retrieval, one share per key, cached output from a previous seed,
duplicate logical/share keys, and extra logical/share fields. These negative
controls guard the grader itself; they are not a substitute for repeated live
runs with fresh seeds.
