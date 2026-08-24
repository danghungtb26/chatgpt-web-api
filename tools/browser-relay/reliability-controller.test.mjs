import assert from "node:assert/strict";
import test from "node:test";
import {
	RELIABILITY_FAILURE_KINDS,
	ReliabilityController,
} from "./reliability-controller.mjs";

test("degrades immediately, paces new starts, and recovers only after cooldown", () => {
	const controller = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 2,
		degradedConcurrency: 1,
		cooldownMs: 1_000,
		recoverySuccesses: 3,
		degradedMinIntervalMs: 200,
		windowSize: 10,
		targetFailurePPM: 100,
	});
	assert.equal(controller.capacity, 2);
	assert.equal(controller.state, "stable");

	let snapshot = controller.recordFailure({
		kind: RELIABILITY_FAILURE_KINDS.UPSTREAM_TRANSIENT,
		now: 100,
	});
	assert.equal(controller.capacity, 1);
	assert.equal(snapshot.state, "degraded");
	assert.equal(snapshot.cooldown_remaining_ms, 1_000);
	assert.equal(snapshot.next_start_delay_ms, 200);
	assert.equal(controller.reserveStart(150), 150);
	assert.equal(controller.reserveStart(300), 200);

	snapshot = controller.recordSuccess(1_099);
	assert.equal(snapshot.recovery_successes, 0);
	snapshot = controller.recordSuccess(1_100);
	assert.equal(snapshot.recovery_successes, 1);
	snapshot = controller.recordSuccess(1_101);
	assert.equal(snapshot.recovery_successes, 2);
	snapshot = controller.recordSuccess(1_102);
	assert.equal(snapshot.state, "stable");
	assert.equal(snapshot.capacity, 2);
	assert.equal(snapshot.recovery_successes, 0);
	assert.equal(snapshot.next_start_delay_ms, 0);
});

test("local overload counts against availability without reducing upstream capacity", () => {
	const controller = new ReliabilityController({ maxConcurrency: 3, stableConcurrency: 2 });
	const snapshot = controller.recordFailure({
		kind: RELIABILITY_FAILURE_KINDS.LOCAL_OVERLOAD,
		degrade: false,
		now: 10,
	});
	assert.equal(snapshot.state, "stable");
	assert.equal(snapshot.capacity, 2);
	assert.equal(snapshot.total_failures, 1);
	assert.equal(snapshot.failure_counts.local_overload, 1);
});

test("can degrade for a hidden retry without counting a user-visible outcome", () => {
	const controller = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 2,
		degradedConcurrency: 1,
		cooldownMs: 1_000,
		degradedMinIntervalMs: 200,
	});
	const snapshot = controller.degrade(100);
	assert.equal(snapshot.state, "degraded");
	assert.equal(snapshot.capacity, 1);
	assert.equal(snapshot.next_start_delay_ms, 200);
	assert.equal(snapshot.total_outcomes, 0);
	assert.equal(snapshot.total_failures, 0);
	assert.equal(snapshot.rolling_sample_size, 0);
});

test("soft throttle uses intermediate capacity and shorter pacing", () => {
	const controller = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 3,
		throttledConcurrency: 2,
		degradedConcurrency: 1,
		cooldownMs: 1_000,
		throttledMinIntervalMs: 25,
		degradedMinIntervalMs: 200,
	});
	let snapshot = controller.throttle(100);
	assert.equal(snapshot.state, "throttled");
	assert.equal(snapshot.capacity, 2);
	assert.equal(snapshot.throttled_concurrency, 2);
	assert.equal(snapshot.next_start_delay_ms, 25);
	assert.equal(snapshot.total_outcomes, 0);
	assert.equal(controller.reserveStart(110), 15);
	snapshot = controller.recordSuccess(1_100);
	assert.equal(snapshot.state, "throttled");
	assert.equal(snapshot.recovery_successes, 1);
	snapshot = controller.recordSuccess(1_101);
	assert.equal(snapshot.state, "stable");
	assert.equal(snapshot.capacity, 3);
	controller.degrade(120);
	assert.equal(controller.state, "degraded");
	assert.equal(controller.capacity, 1);
});

test("hard degradation requires a burst of user-visible failures", () => {
	const controller = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 3,
		throttledConcurrency: 2,
		degradedConcurrency: 1,
		hardDegradeFailureThreshold: 2,
		hardDegradeWindowMs: 500,
	});
	let snapshot = controller.recordAdaptiveFailure({
		kind: RELIABILITY_FAILURE_KINDS.UPSTREAM_TRANSIENT,
		now: 100,
	});
	assert.equal(snapshot.state, "throttled");
	assert.equal(snapshot.capacity, 2);
	assert.equal(snapshot.adaptive_failure_burst_count, 1);
	assert.equal(snapshot.total_failures, 1);

	snapshot = controller.recordAdaptiveFailure({
		kind: RELIABILITY_FAILURE_KINDS.OPERATION_TIMEOUT,
		now: 200,
	});
	assert.equal(snapshot.state, "degraded");
	assert.equal(snapshot.capacity, 1);
	assert.equal(snapshot.adaptive_failure_burst_count, 2);
	assert.equal(snapshot.total_failures, 2);

	const isolated = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 3,
		throttledConcurrency: 2,
		hardDegradeFailureThreshold: 2,
		hardDegradeWindowMs: 500,
	});
	isolated.recordAdaptiveFailure({ kind: RELIABILITY_FAILURE_KINDS.UPSTREAM_TRANSIENT, now: 100 });
	snapshot = isolated.recordAdaptiveFailure({ kind: RELIABILITY_FAILURE_KINDS.UPSTREAM_TRANSIENT, now: 601 });
	assert.equal(snapshot.state, "throttled");
	assert.equal(snapshot.capacity, 2);
	assert.equal(snapshot.adaptive_failure_burst_count, 1);
});

test("measures the exact 10,000-outcome 99.99 percent failure budget", () => {
	const controller = new ReliabilityController({
		maxConcurrency: 1,
		windowSize: 10_000,
		targetFailurePPM: 100,
		cooldownMs: 0,
		recoverySuccesses: 1,
		degradedMinIntervalMs: 0,
	});
	for (let index = 0; index < 9_999; index += 1) controller.recordSuccess(index);
	let snapshot = controller.recordFailure({
		kind: RELIABILITY_FAILURE_KINDS.RELAY_INTERNAL,
		degrade: false,
		now: 9_999,
	});
	assert.equal(snapshot.rolling_sample_size, 10_000);
	assert.equal(snapshot.rolling_failures, 1);
	assert.equal(snapshot.rolling_failure_rate_ppm, 100);
	assert.equal(snapshot.window_failure_budget, 1);
	assert.equal(snapshot.rolling_failure_budget_remaining, 0);
	assert.equal(snapshot.slo_evaluable, true);
	assert.equal(snapshot.slo_met, true);

	snapshot = controller.recordFailure({
		kind: RELIABILITY_FAILURE_KINDS.RELAY_INTERNAL,
		degrade: false,
		now: 10_000,
	});
	assert.equal(snapshot.rolling_sample_size, 10_000);
	assert.equal(snapshot.rolling_failures, 2);
	assert.equal(snapshot.rolling_failure_rate_ppm, 200);
	assert.equal(snapshot.rolling_failure_budget_remaining, -1);
	assert.equal(snapshot.slo_met, false);
	assert.equal(Object.isFrozen(snapshot), true);
	assert.equal(Object.isFrozen(snapshot.failure_counts), true);
});

test("does not claim the SLO before a complete measurement window", () => {
	const controller = new ReliabilityController({ maxConcurrency: 2, windowSize: 10_000 });
	const snapshot = controller.recordSuccess(1);
	assert.equal(snapshot.slo_evaluable, false);
	assert.equal(snapshot.slo_met, null);
	assert.equal(snapshot.rolling_failure_rate_ppm, 0);
});

test("restores the exact rolling window and conservatively resumes degraded control", () => {
	const original = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 2,
		degradedConcurrency: 1,
		windowSize: 5,
		cooldownMs: 1_000,
		degradedMinIntervalMs: 200,
	});
	original.recordSuccess(1);
	original.recordFailure({ kind: RELIABILITY_FAILURE_KINDS.UPSTREAM_TRANSIENT, now: 2 });
	original.recordSuccess(3);
	const durable = original.exportState();

	const restored = new ReliabilityController({
		maxConcurrency: 3,
		stableConcurrency: 2,
		degradedConcurrency: 1,
		windowSize: 5,
		cooldownMs: 1_000,
		degradedMinIntervalMs: 200,
		initialState: durable,
		restoreControlState: true,
	});
	const snapshot = restored.snapshot(performance.now());
	assert.equal(snapshot.total_outcomes, 3);
	assert.equal(snapshot.total_successes, 2);
	assert.equal(snapshot.total_failures, 1);
	assert.equal(snapshot.rolling_sample_size, 3);
	assert.equal(snapshot.rolling_failures, 1);
	assert.equal(snapshot.failure_counts.upstream_transient, 1);
	assert.equal(snapshot.state, "degraded");
	assert.equal(snapshot.capacity, 1);
	assert.ok(snapshot.cooldown_remaining_ms > 0);
	assert.deepEqual(restored.exportState().window_values, durable.window_values);
});

test("rejects inconsistent durable reliability state", () => {
	const controller = new ReliabilityController({ maxConcurrency: 1, windowSize: 3 });
	controller.recordSuccess(1);
	const state = { ...controller.exportState(), total_failures: 1 };
	assert.throws(
		() => new ReliabilityController({ maxConcurrency: 1, windowSize: 3, initialState: state }),
		/outcome totals are inconsistent/,
	);
});

test("rejects invalid reliability configuration and outcomes", () => {
	assert.throws(
		() => new ReliabilityController({ maxConcurrency: 2, stableConcurrency: 3 }),
		/stableConcurrency must be a safe integer/,
	);
	assert.throws(
		() => new ReliabilityController({ maxConcurrency: 3, stableConcurrency: 2, degradedConcurrency: 3 }),
		/degradedConcurrency must be a safe integer/,
	);
	assert.throws(
		() => new ReliabilityController({ maxConcurrency: 3, stableConcurrency: 3, throttledConcurrency: 1, degradedConcurrency: 2 }),
		/throttledConcurrency must be a safe integer/,
	);
	assert.throws(
		() => new ReliabilityController({ hardDegradeFailureThreshold: 0 }),
		/hardDegradeFailureThreshold must be a safe integer/,
	);
	const controller = new ReliabilityController();
	assert.throws(() => controller.recordFailure({ kind: "unknown", now: 0 }), /known reliability failure kind/);
	assert.throws(() => controller.recordAdaptiveFailure({ kind: "unknown", now: 0 }), /known reliability failure kind/);
	assert.throws(() => controller.recordFailure({ degrade: "yes", now: 0 }), /degrade must be a boolean/);
	assert.throws(() => controller.recordSuccess(-1), /finite non-negative number/);
	assert.throws(() => new ReliabilityController({ restoreControlState: "yes" }), /restoreControlState must be a boolean/);
});
