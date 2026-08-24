import assert from "node:assert/strict";
import test from "node:test";
import { assistantProgressFailure } from "./assistant-progress.mjs";

const base = {
	startedAt: 1_000,
	newTurnSeenAt: null,
	textLength: 0,
	stopControlCount: 0,
	streamMarkerCount: 0,
	networkResponseSeen: false,
	startTimeoutMs: 45_000,
	emptyTimeoutMs: 30_000,
	overallTimeoutMs: 210_000,
};

test("idle operations fail promptly when no assistant turn starts", () => {
	assert.equal(assistantProgressFailure({ ...base, now: 45_999 }), null);
	assert.deepEqual(assistantProgressFailure({ ...base, now: 46_000 }), {
		phase: "start",
		message: "assistant turn did not start",
	});
});

test("an empty inactive assistant turn is treated as a transient stall", () => {
	const input = { ...base, newTurnSeenAt: 5_000 };
	assert.equal(assistantProgressFailure({ ...input, now: 34_999 }), null);
	assert.deepEqual(assistantProgressFailure({ ...input, now: 35_000 }), {
		phase: "empty",
		message: "assistant response remained empty",
	});
});

test("visible generation or an observed network response suppresses idle timeouts", () => {
	assert.equal(assistantProgressFailure({ ...base, now: 100_000, stopControlCount: 1 }), null);
	assert.equal(assistantProgressFailure({ ...base, now: 100_000, streamMarkerCount: 1 }), null);
	assert.equal(assistantProgressFailure({ ...base, now: 100_000, networkResponseSeen: true }), null);
	assert.equal(assistantProgressFailure({ ...base, now: 100_000, newTurnSeenAt: 2_000, textLength: 1 }), null);
});

test("the overall deadline still bounds actively generating operations", () => {
	assert.deepEqual(assistantProgressFailure({
		...base,
		now: 211_000,
		stopControlCount: 1,
		networkResponseSeen: true,
	}), {
		phase: "overall",
		message: "assistant response timed out",
	});
});

test("invalid timestamp input is rejected", () => {
	assert.throws(() => assistantProgressFailure({ ...base, now: 999 }), /monotonic timestamps/);
	assert.throws(() => assistantProgressFailure({ ...base, now: 2_000, newTurnSeenAt: 3_000 }), /operation interval/);
});
