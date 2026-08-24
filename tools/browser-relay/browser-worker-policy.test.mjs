import assert from "node:assert/strict";
import test from "node:test";
import { canReuseConversationPage, shouldCollectIdleWarmPage, shouldRetireIdlePage } from "./browser-worker-policy.mjs";

test("fresh work reuses only an empty ChatGPT home page", () => {
	assert.equal(canReuseConversationPage({ url: "https://chatgpt.com/", turnCount: 0 }), true);
	assert.equal(canReuseConversationPage({ url: "https://chatgpt.com/?model=auto", turnCount: 0 }), true);
	assert.equal(canReuseConversationPage({ url: "https://chatgpt.com/", turnCount: 1 }), false);
	assert.equal(canReuseConversationPage({ url: "about:blank", turnCount: 0 }), false);
});

test("continuations reuse only the exact conversation page", () => {
	assert.equal(canReuseConversationPage({ url: "https://chatgpt.com/c/conversation_123/", conversationID: "conversation_123", turnCount: 4 }), true);
	assert.equal(canReuseConversationPage({ url: "https://chatgpt.com/c/other", conversationID: "conversation_123", turnCount: 4 }), false);
});

test("idle retirement preserves the warm floor and excludes active workers", () => {
	const idle = {
		pageOpen: true,
		busy: false,
		operationActive: false,
		warming: false,
		resetting: false,
		lastUsedAt: 1_000,
		now: 61_000,
		minWarmWorkers: 1,
		idlePageMs: 60_000,
	};
	assert.equal(shouldRetireIdlePage({ ...idle, workerID: 0 }), false);
	assert.equal(shouldRetireIdlePage({ ...idle, workerID: 1 }), true);
	assert.equal(shouldRetireIdlePage({ ...idle, workerID: 1, busy: true }), false);
	assert.equal(shouldRetireIdlePage({ ...idle, workerID: 1, lastUsedAt: 1_001 }), false);
});

test("idle collection runs once per use only on warm-floor pages", () => {
	const idle = {
		pageOpen: true,
		busy: false,
		operationActive: false,
		warming: false,
		resetting: false,
		collecting: false,
		lastUsedAt: 1_000,
		lastGCAt: 0,
		now: 61_000,
		minWarmWorkers: 1,
		idlePageMs: 60_000,
	};
	assert.equal(shouldCollectIdleWarmPage({ ...idle, workerID: 0 }), true);
	assert.equal(shouldCollectIdleWarmPage({ ...idle, workerID: 1 }), false);
	assert.equal(shouldCollectIdleWarmPage({ ...idle, workerID: 0, lastGCAt: 1_000 }), false);
	assert.equal(shouldCollectIdleWarmPage({ ...idle, workerID: 0, operationActive: true }), false);
});
