import assert from "node:assert/strict";
import test from "node:test";
import { fillRichComposer } from "./composer-input.mjs";

function fixture({ exposeInsertedText = true, rejectInsert = false } = {}) {
	const state = { text: "stale", insertCalls: 0, sequentialCalls: 0, keys: [] };
	const prompt = {
		async click() {},
		async pressSequentially(text) { state.sequentialCalls++; state.text = text; },
		async evaluate(callback) {
			return callback({ value: undefined, innerText: state.text, textContent: state.text });
		},
	};
	const page = {
		keyboard: {
			async press(key) { state.keys.push(key); if (key === "Backspace") state.text = ""; },
			async insertText(text) {
				state.insertCalls++;
				if (rejectInsert) throw new Error("unsupported");
				state.text = exposeInsertedText ? text : "frontend-normalized-the-input";
			},
		},
	};
	return { page, prompt, state };
}

test("rich composer uses one insertText operation when the DOM verifies", async () => {
	const { page, prompt, state } = fixture();
	assert.equal(await fillRichComposer(page, prompt, "fast\ninput"), "insert_text");
	assert.equal(state.insertCalls, 1);
	assert.equal(state.sequentialCalls, 0);
	assert.equal(state.text, "fast\ninput");
});

test("rich composer falls back to sequential events after a verification mismatch", async () => {
	const { page, prompt, state } = fixture({ exposeInsertedText: false });
	assert.equal(await fillRichComposer(page, prompt, "safe input"), "sequential_fallback");
	assert.equal(state.insertCalls, 1);
	assert.equal(state.sequentialCalls, 1);
	assert.equal(state.text, "safe input");
});

test("rich composer falls back when insertText is rejected", async () => {
	const { page, prompt, state } = fixture({ rejectInsert: true });
	assert.equal(await fillRichComposer(page, prompt, "safe input"), "sequential_fallback");
	assert.equal(state.sequentialCalls, 1);
});
