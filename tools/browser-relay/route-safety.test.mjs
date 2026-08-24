import assert from "node:assert/strict";
import test from "node:test";
import {
	createRouteFailureSignal,
	markRetryUnsafe,
	safeRouteErrorMessage,
} from "./route-safety.mjs";

test("route failures reject the active operation with redacted diagnostics", async () => {
	let submitted = false;
	const signal = createRouteFailureSignal({ retrySafe: () => !submitted });
	const pending = signal.race(() => new Promise(() => {}));
	assert.equal(signal.fail(new Error("route.fetch aborted\nauthorization: Bearer secret-value")), true);
	await assert.rejects(pending, (error) => {
		assert.equal(error.code, "browser_route_failed");
		assert.equal(error.retrySafe, undefined);
		assert.equal(error.message, "route handler failed: route.fetch aborted");
		return true;
	});
});

test("submitted generations are explicitly unsafe to retry", async () => {
	let submitted = true;
	const signal = createRouteFailureSignal({ retrySafe: () => !submitted });
	const pending = signal.race(() => new Promise(() => {}));
	signal.fail(new Error("route.fetch: aborted"));
	await assert.rejects(pending, (error) => {
		assert.equal(error.retrySafe, false);
		return true;
	});
});

test("closed signals ignore late route failures", async () => {
	const signal = createRouteFailureSignal();
	signal.close();
	assert.equal(signal.fail(new Error("late failure")), false);
	assert.equal(await signal.race(async () => "ok"), "ok");
});

test("retry-unsafe marking preserves the original error", () => {
	const error = new Error("dom observation failed");
	assert.equal(markRetryUnsafe(error), error);
	assert.equal(error.retrySafe, false);
});

test("safe route messages redact browser credentials and identity headers", () => {
	for (const [input, expected] of [
		["authorization: Bearer abc.def.ghi\nx-conduit-token: hidden", "authorization: [redacted]"],
		["cookie: session=secret; other=value", "cookie: [redacted]"],
		["set-cookie: session=secret", "set-cookie: [redacted]"],
		["chatgpt-account-id: account-secret", "chatgpt-account-id: [redacted]"],
		["oai-device-id: device-secret", "oai-device-id: [redacted]"],
		["oai-session-id: session-secret", "oai-session-id: [redacted]"],
	]) {
		const message = safeRouteErrorMessage(new Error(input));
		assert.equal(message, expected);
		assert.doesNotMatch(message, /abc|hidden|secret/);
	}
});
