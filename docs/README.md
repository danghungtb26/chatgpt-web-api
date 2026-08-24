# Documentation

- [`API_COMPATIBILITY.md`](API_COMPATIBILITY.md): implemented OpenAI-compatible behavior, accepted defaults, and explicit rejections.
- [`openapi.json`](openapi.json): OpenAPI 3.1 schema for the implemented text-output and base64 image-input subset.
- [`SDK_COMPATIBILITY.md`](SDK_COMPATIBILITY.md): verified official Python, Node.js, and Go SDK versions and tested surfaces.
- [`LIVE_SMOKE.md`](LIVE_SMOKE.md): credential-safe end-to-end checks for an operator-owned running gateway.
- [`OPERATIONS.md`](OPERATIONS.md): health, readiness, metrics, logging, and shutdown behavior.
- [`REQUIREMENTS_BROKER.md`](REQUIREMENTS_BROKER.md): allowlisted short-lived header broker contract and security boundary.
- [`BROWSER_RELAY.md`](BROWSER_RELAY.md): credential-backed persistent embedded frontend, lifecycle, and explicit limitations.
- [`PROJECT_STATUS.md`](PROJECT_STATUS.md): current engineering progress, verification status, blockers, and next work queue.
- [`research/codex-chatgpt-auth.md`](research/codex-chatgpt-auth.md): evidence and limits behind the OAuth-first normal Web transport design.
- [`research/chatgpt-conversation-prepare.md`](research/chatgpt-conversation-prepare.md): operator-observed successful prepare → conversation flow using header names only.
- [`research/codex-desktop-chat-transport.md`](research/codex-desktop-chat-transport.md): credential-free static analysis of the Codex Desktop embedded ordinary ChatGPT transport.
- [`research/prepare-shape-observer.js`](research/prepare-shape-observer.js): browser observer that records prepare JSON field names, types, and string lengths without recording values.

The documentation deliberately distinguishes implemented behavior from accepted no-op defaults and unsupported features. The OpenAPI document does not advertise endpoints or capabilities that the gateway cannot represent faithfully. Research observers must not capture cookie, authorization, Sentinel, conduit, prompt, or response values.
