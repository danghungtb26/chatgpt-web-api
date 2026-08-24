export const RELAY_STREAM_CONTENT_TYPE = "application/x-ndjson";

import { canonicalToolsUsed } from "./tool-usage.mjs";

export function acceptsRelayStream(value) {
	return String(value || "").toLowerCase().split(",").some((item) => item.trim().split(";", 1)[0] === RELAY_STREAM_CONTENT_TYPE);
}

function normalizeText(value) {
	return String(value || "").replace(/\r\n?/g, "\n").replace(/[\u200B-\u200D\uFEFF]/g, "").trim();
}

export class BufferedTextPublisher {
	#emit;
	#holdback;
	#maxLength;
	#text = "";

	constructor(emit, { holdback = 64, maxLength = 524_288 } = {}) {
		if (typeof emit !== "function") throw new TypeError("emit must be a function");
		if (!Number.isSafeInteger(holdback) || holdback < 0 || holdback > 4096) {
			throw new TypeError("holdback must be an integer between 0 and 4096");
		}
		if (!Number.isSafeInteger(maxLength) || maxLength < 1 || maxLength > 50_000_000) {
			throw new TypeError("maxLength must be an integer between 1 and 50000000");
		}
		this.#emit = emit;
		this.#holdback = holdback;
		this.#maxLength = maxLength;
	}

	get text() {
		return this.#text;
	}

	push(value) {
		return this.#publish(value, false);
	}

	finish(value) {
		const result = this.#publish(value, true);
		if (result.diverged) throw new Error("incremental browser text diverged from the completed response");
		return result;
	}

	#publish(value, final) {
		const candidate = normalizeText(value);
		if (candidate.length > this.#maxLength) throw new RangeError("assistant output exceeded the relay limit");
		if (!candidate.startsWith(this.#text)) return Object.freeze({ delta: "", text: candidate, diverged: true });
		const emitThrough = final ? candidate.length : Math.max(0, candidate.length - this.#holdback);
		const delta = emitThrough > this.#text.length ? candidate.slice(this.#text.length, emitThrough) : "";
		if (delta) {
			this.#emit(delta);
			this.#text += delta;
		}
		return Object.freeze({ delta, text: candidate, diverged: false });
	}
}

function validConversationID(value) {
	const text = String(value || "").trim();
	return /^[A-Za-z0-9_-]{8,128}$/.test(text) ? text : null;
}

/** Writes a bounded append-only loopback stream while retaining the final text
 * for exact reconciliation with the browser's completed response. */
export class RelayNDJSONStream {
	#response;
	#started = false;
	#ended = false;
	#text = "";

	constructor(response) {
		if (!response || typeof response.write !== "function" || typeof response.end !== "function") {
			throw new TypeError("response must be a writable HTTP response");
		}
		this.#response = response;
	}

	get started() {
		return this.#started;
	}

	get text() {
		return this.#text;
	}

	emitText(value) {
		const text = String(value || "");
		if (!text) return;
		if (this.#ended) throw new Error("relay stream is already complete");
		this.#start();
		this.#text += text;
		this.#write({ type: "text_delta", text });
	}

	finish(result = {}) {
		if (this.#ended) return;
		const finalText = String(result?.text || "");
		if (!finalText.startsWith(this.#text)) {
			throw new Error("incremental browser text diverged from the completed response");
		}
		this.emitText(finalText.slice(this.#text.length));
		this.#start();
		const done = {
			type: "done",
			conversation_id: validConversationID(result?.conversation_id),
		};
		const toolsUsed = canonicalToolsUsed(result?.tools_used);
		if (toolsUsed.length) done.tools_used = toolsUsed;
		this.#write(done);
		this.#ended = true;
		this.#response.end();
	}

	fail({ status = 502, code = "browser_relay_operation_failed", message = "browser relay operation failed", retryAfter = 0 } = {}) {
		if (this.#ended) return;
		this.#start();
		this.#write({
			type: "error",
			status: Number.isSafeInteger(status) ? status : 502,
			code: String(code || "browser_relay_operation_failed"),
			message: String(message || "browser relay operation failed"),
			retry_after: Number.isSafeInteger(retryAfter) && retryAfter > 0 ? retryAfter : 0,
		});
		this.#ended = true;
		this.#response.end();
	}

	#start() {
		if (this.#started) return;
		this.#started = true;
		this.#response.writeHead(200, {
			"Content-Type": `${RELAY_STREAM_CONTENT_TYPE}; charset=utf-8`,
			"Cache-Control": "no-cache",
			"X-Accel-Buffering": "no",
		});
		if (typeof this.#response.flushHeaders === "function") this.#response.flushHeaders();
	}

	#write(value) {
		this.#response.write(`${JSON.stringify(value)}\n`);
	}
}
