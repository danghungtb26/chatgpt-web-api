import assert from "node:assert/strict";
import test from "node:test";
import { normalizeAssistantText, readAssistantText } from "./assistant-text.mjs";

function messageFixture({ candidates = {}, fallback = "" } = {}) {
	return {
		locator(selector) {
			const value = candidates[selector];
			return {
				async count() { return value == null ? 0 : 1; },
				first() {
					return {
						async innerText() {
							if (value instanceof Error) throw value;
							return value;
						},
					};
				},
			};
		},
		async evaluate() { return fallback; },
	};
}

test("reads the assistant markdown body instead of message controls", async () => {
	const message = messageFixture({
		candidates: { ".markdown": "token-123" },
		fallback: "token-123\nCopy\nGood response\nBad response",
	});
	assert.equal(await readAssistantText(message), "token-123");
});

test("reads the mobile assistant markdown instead of its attribution label", async () => {
	const message = messageFixture({
		candidates: {
			'[data-assistant-markdown]': "DIAG_OK",
			'[class*="prose"]': "ChatGPT says:",
		},
		fallback: "ChatGPT says:\nDIAG_OK",
	});
	assert.equal(await readAssistantText(message), "DIAG_OK");
});

test("mobile assistant fallback excludes message action controls", async () => {
	const message = messageFixture({ fallback: "DIAG_OK" });
	assert.equal(await readAssistantText(message), "DIAG_OK");
});

test("falls back when a streamed body locator is replaced", async () => {
	const message = messageFixture({
		candidates: { '[data-message-content]': new Error("detached") },
		fallback: "fallback answer",
	});
	assert.equal(await readAssistantText(message), "fallback answer");
});

test("normalizes line endings and invisible formatting characters", () => {
	assert.equal(normalizeAssistantText("\ufeffanswer\u200b\r\n"), "answer");
});
