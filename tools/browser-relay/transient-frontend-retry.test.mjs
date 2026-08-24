import assert from "node:assert/strict";
import test from "node:test";
import {
	isTransientFrontendUnavailable,
	retryTransientFrontendOnce,
} from "./transient-frontend-retry.mjs";

function temporaryFrontendError(message = "temporary frontend failure") {
	return Object.assign(new Error(message), {
		code: "upstream_frontend_unavailable",
		status: 503,
		retrySafe: false,
	});
}

test("retries one classified frontend 503 and returns the recovered result", async () => {
	const events = [];
	let calls = 0;
	const result = await retryTransientFrontendOnce(async (attempt) => {
		calls += 1;
		events.push(`operation:${attempt}`);
		if (attempt === 0) throw temporaryFrontendError();
		return { text: "DIAG_OK" };
	}, {
		onRetryScheduled: () => events.push("scheduled"),
		beforeRetry: async () => events.push("backoff"),
		onRetryAttempt: () => events.push("attempted"),
		onRetrySuccess: () => events.push("recovered"),
	});

	assert.deepEqual(result, { text: "DIAG_OK" });
	assert.equal(calls, 2);
	assert.deepEqual(events, ["operation:0", "scheduled", "backoff", "attempted", "operation:1", "recovered"]);
});

test("stops after the second classified frontend 503", async () => {
	const secondError = temporaryFrontendError("second failure");
	let calls = 0;
	let exhausted = 0;
	await assert.rejects(
		retryTransientFrontendOnce(async () => {
			calls += 1;
			if (calls === 1) throw temporaryFrontendError("first failure");
			throw secondError;
		}, { onRetryFailure: () => { exhausted += 1; } }),
		(error) => error === secondError,
	);
	assert.equal(calls, 2);
	assert.equal(exhausted, 1);
});

test("does not retry queue pressure, unknown 503, or other status codes", async () => {
	for (const error of [
		Object.assign(new Error("queue full"), { code: "relay_queue_full", status: 503 }),
		Object.assign(new Error("unknown"), { code: "other", status: 503 }),
		Object.assign(new Error("bad gateway"), { code: "upstream_frontend_unavailable", status: 502 }),
	]) {
		let calls = 0;
		await assert.rejects(retryTransientFrontendOnce(async () => {
			calls += 1;
			throw error;
		}), (caught) => caught === error);
		assert.equal(calls, 1);
		assert.equal(isTransientFrontendUnavailable(error), false);
	}
});

test("cancellation during backoff prevents the retry attempt", async () => {
	const cancelled = new Error("cancelled");
	let calls = 0;
	let cancellationEvents = 0;
	await assert.rejects(retryTransientFrontendOnce(async () => {
		calls += 1;
		throw temporaryFrontendError();
	}, {
		beforeRetry: async () => { throw cancelled; },
		onRetryCancelled: (error) => {
			assert.equal(error, cancelled);
			cancellationEvents += 1;
		},
	}), (error) => error === cancelled);
	assert.equal(calls, 1);
	assert.equal(cancellationEvents, 1);
});

test("does not replay after downstream streaming has committed output", async () => {
	let attempts = 0;
	await assert.rejects(
		() => retryTransientFrontendOnce(async () => {
			attempts++;
			throw temporaryFrontendError();
		}, { canRetry: () => false }),
		(error) => error?.code === "upstream_frontend_unavailable",
	);
	assert.equal(attempts, 1);
});
