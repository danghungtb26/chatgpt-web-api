import assert from "node:assert/strict";
import test from "node:test";
import { normalizeRequestID } from "./request-id.mjs";

test("accepts bounded local request IDs", () => {
	assert.equal(normalizeRequestID("req_0123456789abcdef"), "req_0123456789abcdef");
	assert.equal(normalizeRequestID(" req_safe-123 "), "req_safe-123");
});

test("rejects external, injected, array, and oversized request IDs", () => {
	for (const value of [
		"external-id",
		"req_bad\nheader",
		["req_one", "req_two"],
		`req_${"x".repeat(129)}`,
		null,
	]) assert.equal(normalizeRequestID(value), null);
});
