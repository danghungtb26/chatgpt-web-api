import assert from "node:assert/strict";
import test from "node:test";
import { dispatchBrowserRoute } from "./browser-route.mjs";

test("conversation routes stream through the browser without route.fetch buffering", async () => {
	const calls = [];
	const route = {
		async continue(options) { calls.push(["continue", options]); },
		async fetch() { calls.push(["fetch"]); throw new Error("must not fetch"); },
		async fulfill() { calls.push(["fulfill"]); },
	};
	const result = await dispatchBrowserRoute(route, {
		url: "https://chatgpt.com/backend-api/f/conversation",
		headers: { authorization: "Bearer token" },
		postData: "{}",
		streamConversation: true,
	});
	assert.equal(result, "continued");
	assert.deepEqual(calls, [["continue", {
		url: "https://chatgpt.com/backend-api/f/conversation",
		headers: { authorization: "Bearer token" },
		postData: "{}",
	}]]);
});

test("non-conversation routes retain fetch and fulfill behavior", async () => {
	const upstream = { status: 200 };
	const calls = [];
	const route = {
		async continue() { calls.push(["continue"]); },
		async fetch(options) { calls.push(["fetch", options]); return upstream; },
		async fulfill(options) { calls.push(["fulfill", options]); },
	};
	const result = await dispatchBrowserRoute(route, {
		url: "https://chatgpt.com/backend-api/models",
		headers: { accept: "application/json" },
	});
	assert.equal(result, "fulfilled");
	assert.deepEqual(calls, [
		["fetch", {
			url: "https://chatgpt.com/backend-api/models",
			headers: { accept: "application/json" },
			postData: undefined,
			timeout: 300_000,
			maxRedirects: 10,
		}],
		["fulfill", { response: upstream }],
	]);
});
