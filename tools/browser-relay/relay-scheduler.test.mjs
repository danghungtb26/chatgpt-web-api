import assert from "node:assert/strict";
import test from "node:test";
import {
	RELAY_SCHEDULER_ERROR_CODES,
	RelayScheduler,
	RelaySchedulerError,
} from "./relay-scheduler.mjs";

function deferred() {
	let resolve;
	let reject;
	const promise = new Promise((resolvePromise, rejectPromise) => {
		resolve = resolvePromise;
		reject = rejectPromise;
	});
	return { promise, resolve, reject };
}

function schedulerError(code, status, retryAfter) {
	return (error) => {
		assert.ok(error instanceof RelaySchedulerError);
		assert.equal(error.code, code);
		assert.equal(error.status, status);
		assert.equal(error.retryAfter, retryAfter);
		assert.deepEqual(Object.keys(error.toJSON()).sort(), [
			"code",
			"message",
			"name",
			"retryAfter",
			"status",
		]);
		return true;
	};
}

test("runs accepted jobs in FIFO order with exactly one active owner", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 2,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const gates = new Map([
		["a", deferred()],
		["b", deferred()],
		["c", deferred()],
	]);
	const starts = new Map([
		["a", deferred()],
		["b", deferred()],
		["c", deferred()],
	]);
	const started = [];
	let active = 0;
	let maximumActive = 0;

	const schedule = (name) => scheduler.enqueue(async (context) => {
		started.push(name);
		active += 1;
		maximumActive = Math.max(maximumActive, active);
		assert.equal(context.owner, name);
		assert.equal(context.isActiveOwner(), true);
		assert.equal(scheduler.isActiveOwner(context.ownership), true);
		starts.get(name).resolve();
		await gates.get(name).promise;
		assert.equal(context.isActiveOwner(), true);
		active -= 1;
		return name.toUpperCase();
	}, { owner: name });

	const first = schedule("a");
	const second = schedule("b");
	const third = schedule("c");
	await starts.get("a").promise;
	assert.equal(scheduler.activeOwner, "a");
	assert.equal(scheduler.queuedCount, 2);

	gates.get("a").resolve();
	await starts.get("b").promise;
	assert.equal(await first, "A");
	assert.equal(scheduler.activeOwner, "b");
	gates.get("b").resolve();
	await starts.get("c").promise;
	assert.equal(await second, "B");
	gates.get("c").resolve();
	assert.equal(await third, "C");
	assert.deepEqual(started, ["a", "b", "c"]);
	assert.equal(maximumActive, 1);
	assert.equal(scheduler.size, 0);
	await scheduler.close();
});

test("rejects beyond the configured queue depth with a typed safe error", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 7,
	});
	const activeStarted = deferred();
	const releaseActive = deferred();
	const active = scheduler.enqueue(async () => {
		activeStarted.resolve();
		await releaseActive.promise;
	});
	await activeStarted.promise;
	const queued = scheduler.enqueue(async () => "queued");
	let overflowRan = false;
	await assert.rejects(
		scheduler.enqueue(async () => { overflowRan = true; }),
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.QUEUE_FULL, 503, 7),
	);
	assert.equal(overflowRan, false);
	assert.equal(scheduler.queuedCount, 1);
	releaseActive.resolve();
	await active;
	assert.equal(await queued, "queued");
	await scheduler.close();
});

test("cancelling a queued job removes it and immediately frees queue capacity", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const activeStarted = deferred();
	const releaseActive = deferred();
	const active = scheduler.enqueue(async () => {
		activeStarted.resolve();
		await releaseActive.promise;
	});
	await activeStarted.promise;

	const controller = new AbortController();
	let cancelledRan = false;
	const cancelled = scheduler.enqueue(async () => { cancelledRan = true; }, {
		signal: controller.signal,
	});
	controller.abort(new Error("must not escape"));
	await assert.rejects(
		cancelled,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.ABORTED, 499, 0),
	);
	assert.equal(cancelledRan, false);
	assert.equal(scheduler.queuedCount, 0);

	const replacement = scheduler.enqueue(async () => "replacement");
	releaseActive.resolve();
	await active;
	assert.equal(await replacement, "replacement");
	await scheduler.close();
});

test("expires a queued job at its enqueue deadline", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 3,
	});
	const activeStarted = deferred();
	const releaseActive = deferred();
	const active = scheduler.enqueue(async () => {
		activeStarted.resolve();
		await releaseActive.promise;
	});
	await activeStarted.promise;
	let expiredRan = false;
	const expired = scheduler.enqueue(async () => { expiredRan = true; }, {
		enqueueTimeoutMs: 20,
	});
	await assert.rejects(
		expired,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.ENQUEUE_TIMEOUT, 503, 3),
	);
	assert.equal(expiredRan, false);
	assert.equal(scheduler.queuedCount, 0);
	releaseActive.resolve();
	await active;
	await scheduler.close();
});

test("operation timeout rejects the caller but retains ownership until cleanup settles", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 20,
		retryAfter: 4,
	});
	const activeStarted = deferred();
	const abortObserved = deferred();
	const releaseCleanup = deferred();
	let timedOwnership;
	const timed = scheduler.enqueue(async ({ signal, ownership }) => {
		timedOwnership = ownership;
		activeStarted.resolve();
		await new Promise((resolve) => {
			signal.addEventListener("abort", () => {
				abortObserved.resolve(signal.reason);
				resolve();
			}, { once: true });
		});
		await releaseCleanup.promise;
		return "too late";
	}, { owner: "timed" });
	await activeStarted.promise;
	let nextStarted = false;
	const next = scheduler.enqueue(async () => {
		nextStarted = true;
		return "next";
	});

	await assert.rejects(
		timed,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.OPERATION_TIMEOUT, 504, 4),
	);
	const abortReason = await abortObserved.promise;
	assert.equal(abortReason.code, RELAY_SCHEDULER_ERROR_CODES.OPERATION_TIMEOUT);
	assert.equal(scheduler.activeOwner, "timed");
	assert.equal(scheduler.isActiveOwner(timedOwnership), true);
	assert.equal(nextStarted, false);

	releaseCleanup.resolve();
	assert.equal(await next, "next");
	assert.equal(scheduler.isActiveOwner(timedOwnership), false);
	await scheduler.close();
});

test("abort race is safe on both sides of queued-to-active promotion", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const firstStarted = deferred();
	const releaseFirst = deferred();
	const first = scheduler.enqueue(async () => {
		firstStarted.resolve();
		await releaseFirst.promise;
	});
	await firstStarted.promise;

	const queuedController = new AbortController();
	let queuedInvocations = 0;
	const queued = scheduler.enqueue(async () => { queuedInvocations += 1; }, {
		signal: queuedController.signal,
	});
	releaseFirst.resolve();
	queuedController.abort();
	await assert.rejects(
		queued,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.ABORTED, 499, 0),
	);
	await first;
	assert.equal(queuedInvocations, 0);

	const activeController = new AbortController();
	const activeStarted = deferred();
	const activeAbortObserved = deferred();
	const releaseActiveCleanup = deferred();
	let activeInvocations = 0;
	const active = scheduler.enqueue(async ({ signal }) => {
		activeInvocations += 1;
		activeStarted.resolve();
		await new Promise((resolve) => {
			signal.addEventListener("abort", () => {
				activeAbortObserved.resolve();
				resolve();
			}, { once: true });
		});
		await releaseActiveCleanup.promise;
	}, { signal: activeController.signal });
	await activeStarted.promise;
	let followerStarted = false;
	const follower = scheduler.enqueue(async () => {
		followerStarted = true;
		return "follower";
	});
	activeController.abort();
	await assert.rejects(
		active,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.ABORTED, 499, 0),
	);
	await activeAbortObserved.promise;
	assert.equal(followerStarted, false);
	assert.equal(activeInvocations, 1);
	releaseActiveCleanup.resolve();
	assert.equal(await follower, "follower");
	assert.equal(activeInvocations, 1);
	await scheduler.close();
});

test("drain rejects new jobs while completing accepted FIFO work", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 2,
	});
	const firstStarted = deferred();
	const releaseFirst = deferred();
	const order = [];
	const first = scheduler.enqueue(async () => {
		order.push("first");
		firstStarted.resolve();
		await releaseFirst.promise;
	});
	await firstStarted.promise;
	const second = scheduler.enqueue(async () => { order.push("second"); });
	const drained = scheduler.drain();
	assert.equal(scheduler.state, "draining");
	await assert.rejects(
		scheduler.enqueue(async () => {}),
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.DRAINING, 503, 2),
	);
	releaseFirst.resolve();
	await Promise.all([first, second, drained]);
	assert.deepEqual(order, ["first", "second"]);
	assert.equal(scheduler.state, "closed");
	await assert.rejects(
		scheduler.enqueue(async () => {}),
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.CLOSED, 503, 2),
	);
});

test("close rejects queued and active jobs and waits for active cleanup", async () => {
	const scheduler = new RelayScheduler({
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 5,
	});
	const activeStarted = deferred();
	const closeObserved = deferred();
	const releaseCleanup = deferred();
	const active = scheduler.enqueue(async ({ signal }) => {
		activeStarted.resolve();
		await new Promise((resolve) => {
			signal.addEventListener("abort", () => {
				closeObserved.resolve(signal.reason);
				resolve();
			}, { once: true });
		});
		await releaseCleanup.promise;
	});
	await activeStarted.promise;
	let queuedRan = false;
	const queued = scheduler.enqueue(async () => { queuedRan = true; });
	const closed = scheduler.close();

	await assert.rejects(
		active,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.CLOSED, 503, 5),
	);
	await assert.rejects(
		queued,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.CLOSED, 503, 5),
	);
	const closeReason = await closeObserved.promise;
	assert.equal(closeReason.code, RELAY_SCHEDULER_ERROR_CODES.CLOSED);
	assert.equal(queuedRan, false);
	assert.equal(scheduler.state, "closed");
	assert.equal(scheduler.activeOwner !== null, true);

	releaseCleanup.resolve();
	await closed;
	assert.equal(scheduler.activeOwner, null);
	await assert.rejects(
		scheduler.enqueue(async () => {}),
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.CLOSED, 503, 5),
	);
});

test("runs jobs concurrently in fixed slots and exposes safe capacity metrics", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 2,
		maxQueueDepth: 2,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const gates = new Map([
		["a", deferred()],
		["b", deferred()],
		["c", deferred()],
	]);
	const starts = new Map([
		["a", deferred()],
		["b", deferred()],
		["c", deferred()],
	]);
	const slots = new Map();
	let active = 0;
	let maximumActive = 0;

	const schedule = (name, key) => scheduler.enqueue(async (context) => {
		active += 1;
		maximumActive = Math.max(maximumActive, active);
		slots.set(name, context.slot);
		assert.equal(context.isActiveOwner(), true);
		starts.get(name).resolve();
		await gates.get(name).promise;
		active -= 1;
		return name;
	}, { owner: name, key });

	const first = schedule("a", "private-key-a");
	const second = schedule("b", "private-key-b");
	const third = schedule("c", "private-key-c");
	await Promise.all([starts.get("a").promise, starts.get("b").promise]);

	assert.equal(scheduler.capacity, 2);
	assert.equal(scheduler.activeCount, 2);
	assert.deepEqual(scheduler.activeOwners, ["a", "b"]);
	assert.equal(Object.isFrozen(scheduler.activeOwners), true);
	assert.equal(scheduler.activeOwner, "a");
	assert.equal(scheduler.queuedCount, 1);
	assert.deepEqual([...slots.entries()], [["a", 0], ["b", 1]]);
	const snapshot = scheduler.snapshot();
	assert.equal(Object.isFrozen(snapshot), true);
	assert.equal(Object.isFrozen(snapshot.activeSlots), true);
	assert.deepEqual(snapshot, {
		state: "open",
		capacity: 2,
		maxCapacity: 2,
		activeCount: 2,
		activeSlots: [0, 1],
		availableCapacity: 0,
		queuedCount: 1,
		size: 3,
		keyedActiveCount: 2,
		keyedQueuedCount: 1,
		blockedQueuedCount: 0,
	});
	assert.deepEqual(scheduler.metrics, snapshot);
	const serializedMetrics = JSON.stringify(scheduler.metrics);
	assert.equal(serializedMetrics.includes("private-key-a"), false);
	assert.equal(serializedMetrics.includes("private-key-b"), false);
	assert.equal(serializedMetrics.includes("private-key-c"), false);

	gates.get("b").resolve();
	await starts.get("c").promise;
	assert.equal(await second, "b");
	assert.equal(slots.get("c"), 1);
	assert.deepEqual(scheduler.activeOwners, ["a", "c"]);
	gates.get("a").resolve();
	gates.get("c").resolve();
	assert.deepEqual(await Promise.all([first, third]), ["a", "c"]);
	assert.equal(maximumActive, 2);
	assert.equal(scheduler.activeCount, 0);
	await scheduler.close();
});

test("shrinks and expands effective capacity without interrupting active jobs", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 3,
		maxQueueDepth: 4,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const names = ["a", "b", "c", "d", "e"];
	const gates = new Map(names.map((name) => [name, deferred()]));
	const starts = new Map(names.map((name) => [name, deferred()]));
	const slots = new Map();
	const jobs = names.map((name) => scheduler.enqueue(async ({ slot }) => {
		slots.set(name, slot);
		starts.get(name).resolve();
		await gates.get(name).promise;
		return name;
	}, { owner: name }));

	await Promise.all([starts.get("a").promise, starts.get("b").promise, starts.get("c").promise]);
	assert.deepEqual(scheduler.activeOwners, ["a", "b", "c"]);
	const shrunk = scheduler.setCapacity(1);
	assert.equal(shrunk.capacity, 1);
	assert.equal(shrunk.maxCapacity, 3);
	assert.equal(shrunk.activeCount, 3);
	assert.equal(shrunk.availableCapacity, 0);

	gates.get("a").resolve();
	gates.get("b").resolve();
	await Promise.all([jobs[0], jobs[1]]);
	await new Promise((resolve) => setImmediate(resolve));
	assert.equal(scheduler.activeCount, 1);
	assert.equal(scheduler.queuedCount, 2);
	assert.equal(slots.has("d"), false);

	gates.get("c").resolve();
	await starts.get("d").promise;
	assert.equal(await jobs[2], "c");
	assert.equal(slots.get("d"), 0);
	assert.equal(scheduler.activeCount, 1);
	assert.equal(scheduler.queuedCount, 1);

	const expanded = scheduler.setCapacity(2);
	await starts.get("e").promise;
	assert.equal(expanded.capacity, 2);
	assert.equal(slots.get("e"), 1);
	assert.equal(scheduler.activeCount, 2);
	gates.get("d").resolve();
	gates.get("e").resolve();
	assert.deepEqual(await Promise.all(jobs.slice(3)), ["d", "e"]);
	await scheduler.close();
});

test("rejects effective capacities outside the physical slot range", async () => {
	const scheduler = new RelayScheduler({ maxConcurrency: 3 });
	assert.equal(scheduler.maxCapacity, 3);
	assert.throws(() => scheduler.setCapacity(0), /capacity must be a safe integer/);
	assert.throws(() => scheduler.setCapacity(4), /capacity must not exceed maxConcurrency \(3\)/);
	assert.throws(() => scheduler.setCapacity(1.5), /capacity must be a safe integer/);
	assert.equal(scheduler.capacity, 3);
	await scheduler.close();
});

test("never overlaps equal keys even when spare slots are available", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 3,
		maxQueueDepth: 3,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const key = "tenant-key-that-must-not-leak";
	const gates = [deferred(), deferred(), deferred()];
	const starts = [deferred(), deferred(), deferred()];
	const startOrder = [];
	let keyedActive = 0;
	let maximumKeyedActive = 0;

	const jobs = gates.map((gate, index) => scheduler.enqueue(async () => {
		keyedActive += 1;
		maximumKeyedActive = Math.max(maximumKeyedActive, keyedActive);
		startOrder.push(index);
		starts[index].resolve();
		await gate.promise;
		keyedActive -= 1;
		return index;
	}, { owner: `same-${index}`, key }));

	await starts[0].promise;
	assert.equal(scheduler.activeCount, 1);
	assert.equal(scheduler.queuedCount, 2);
	assert.equal(scheduler.metrics.blockedQueuedCount, 2);
	assert.equal(JSON.stringify(scheduler.metrics).includes(key), false);

	gates[0].resolve();
	await starts[1].promise;
	assert.deepEqual(startOrder, [0, 1]);
	assert.equal(scheduler.activeCount, 1);
	gates[1].resolve();
	await starts[2].promise;
	assert.deepEqual(startOrder, [0, 1, 2]);
	gates[2].resolve();
	assert.deepEqual(await Promise.all(jobs), [0, 1, 2]);
	assert.equal(maximumKeyedActive, 1);
	await scheduler.close();
});

test("bypasses a key-blocked queue head without reordering runnable jobs", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 2,
		maxQueueDepth: 4,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
	});
	const gates = new Map([
		["a1", deferred()],
		["x", deferred()],
		["a2", deferred()],
		["c", deferred()],
	]);
	const starts = new Map([
		["a1", deferred()],
		["x", deferred()],
		["a2", deferred()],
		["c", deferred()],
	]);
	const order = [];
	const schedule = (name, key) => scheduler.enqueue(async () => {
		order.push(name);
		starts.get(name).resolve();
		await gates.get(name).promise;
		return name;
	}, { owner: name, key });

	const a1 = schedule("a1", "key-a");
	const x = schedule("x", "key-x");
	await Promise.all([starts.get("a1").promise, starts.get("x").promise]);
	const a2 = schedule("a2", "key-a");
	const c = schedule("c", "key-c");
	assert.equal(scheduler.queuedCount, 2);

	gates.get("x").resolve();
	await starts.get("c").promise;
	assert.equal(await x, "x");
	assert.deepEqual(order, ["a1", "x", "c"]);
	assert.equal(scheduler.queuedCount, 1);
	assert.equal(scheduler.metrics.blockedQueuedCount, 1);

	gates.get("a1").resolve();
	await starts.get("a2").promise;
	assert.equal(await a1, "a1");
	assert.deepEqual(order, ["a1", "x", "c", "a2"]);
	gates.get("a2").resolve();
	gates.get("c").resolve();
	assert.deepEqual(await Promise.all([a2, c]), ["a2", "c"]);
	await scheduler.close();
});

test("bounds waiting jobs while allowing a different key to use spare capacity", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 2,
		maxQueueDepth: 1,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 11,
	});
	const firstStarted = deferred();
	const releaseFirst = deferred();
	const first = scheduler.enqueue(async () => {
		firstStarted.resolve();
		await releaseFirst.promise;
	}, { key: "shared-key", owner: "first" });
	await firstStarted.promise;

	const sameKeyStarted = deferred();
	const releaseSameKey = deferred();
	const sameKey = scheduler.enqueue(async () => {
		sameKeyStarted.resolve();
		await releaseSameKey.promise;
	}, { key: "shared-key", owner: "same-key" });
	assert.equal(scheduler.queuedCount, 1);
	assert.equal(scheduler.activeCount, 1);

	const otherStarted = deferred();
	const releaseOther = deferred();
	const otherKey = scheduler.enqueue(async () => {
		otherStarted.resolve();
		await releaseOther.promise;
	}, { key: "other-key", owner: "other-key" });
	await otherStarted.promise;
	assert.equal(scheduler.activeCount, 2);
	assert.equal(scheduler.queuedCount, 1);
	await assert.rejects(
		scheduler.enqueue(async () => {}),
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.QUEUE_FULL, 503, 11),
	);

	releaseOther.resolve();
	await otherKey;
	assert.equal(scheduler.activeCount, 1);
	assert.equal(scheduler.queuedCount, 1);
	releaseFirst.resolve();
	await sameKeyStarted.promise;
	await first;
	assert.equal(scheduler.queuedCount, 0);
	releaseSameKey.resolve();
	await sameKey;
	await scheduler.close();
});

test("drain completes all accepted work across multiple active slots", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 2,
		maxQueueDepth: 2,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 6,
	});
	const names = ["a", "b", "c", "d"];
	const gates = new Map(names.map((name) => [name, deferred()]));
	const starts = new Map(names.map((name) => [name, deferred()]));
	const order = [];
	const jobs = names.map((name) => scheduler.enqueue(async () => {
		order.push(name);
		starts.get(name).resolve();
		await gates.get(name).promise;
		return name;
	}, { owner: name }));
	await Promise.all([starts.get("a").promise, starts.get("b").promise]);

	let drainFinished = false;
	const drained = scheduler.drain().then(() => { drainFinished = true; });
	assert.equal(scheduler.state, "draining");
	await assert.rejects(
		scheduler.enqueue(async () => {}),
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.DRAINING, 503, 6),
	);

	gates.get("b").resolve();
	await starts.get("c").promise;
	assert.equal(drainFinished, false);
	gates.get("a").resolve();
	await starts.get("d").promise;
	assert.deepEqual(order, ["a", "b", "c", "d"]);
	assert.equal(scheduler.activeCount, 2);
	gates.get("c").resolve();
	gates.get("d").resolve();
	assert.deepEqual(await Promise.all(jobs), names);
	await drained;
	assert.equal(drainFinished, true);
	assert.equal(scheduler.state, "closed");
});

test("close aborts every active slot and waits for every cleanup", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 3,
		maxQueueDepth: 2,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 8,
	});
	const activeStarts = [deferred(), deferred(), deferred()];
	const aborts = [deferred(), deferred(), deferred()];
	const cleanups = [deferred(), deferred(), deferred()];
	const activeJobs = activeStarts.map((started, index) => scheduler.enqueue(async ({ signal }) => {
		started.resolve();
		await new Promise((resolve) => {
			signal.addEventListener("abort", () => {
				aborts[index].resolve(signal.reason);
				resolve();
			}, { once: true });
		});
		await cleanups[index].promise;
	}, { owner: `active-${index}` }));
	await Promise.all(activeStarts.map(({ promise }) => promise));
	let queuedInvocations = 0;
	const queuedJobs = [
		scheduler.enqueue(async () => { queuedInvocations += 1; }),
		scheduler.enqueue(async () => { queuedInvocations += 1; }),
	];

	let closeFinished = false;
	const closed = scheduler.close().then(() => { closeFinished = true; });
	const rejectionChecks = [...activeJobs, ...queuedJobs].map((job) => assert.rejects(
		job,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.CLOSED, 503, 8),
	));
	const reasons = await Promise.all(aborts.map(({ promise }) => promise));
	assert.equal(reasons.every((reason) => reason.code === RELAY_SCHEDULER_ERROR_CODES.CLOSED), true);
	assert.equal(scheduler.activeCount, 3);
	assert.equal(scheduler.queuedCount, 0);
	assert.equal(queuedInvocations, 0);
	assert.equal(closeFinished, false);

	cleanups[1].resolve();
	await new Promise((resolve) => setImmediate(resolve));
	assert.equal(scheduler.activeCount, 2);
	assert.equal(closeFinished, false);
	cleanups[0].resolve();
	cleanups[2].resolve();
	await Promise.all(rejectionChecks);
	await closed;
	assert.equal(scheduler.activeCount, 0);
	assert.equal(closeFinished, true);
});

test("concurrent operation timeouts retain their slots and keys until cleanup", async () => {
	const scheduler = new RelayScheduler({
		maxConcurrency: 2,
		maxQueueDepth: 2,
		enqueueTimeoutMs: 1_000,
		operationTimeoutMs: 1_000,
		retryAfter: 9,
	});
	const timedStarts = [deferred(), deferred()];
	const aborts = [deferred(), deferred()];
	const cleanups = [deferred(), deferred()];
	const keys = ["timed-secret-a", "timed-secret-b"];
	const timedJobs = keys.map((key, index) => scheduler.enqueue(async ({ signal }) => {
		timedStarts[index].resolve();
		await new Promise((resolve) => {
			signal.addEventListener("abort", () => {
				aborts[index].resolve(signal.reason);
				resolve();
			}, { once: true });
		});
		await cleanups[index].promise;
	}, { key, owner: `timed-${index}`, operationTimeoutMs: 30 }));
	await Promise.all(timedStarts.map(({ promise }) => promise));

	const followerStarts = [deferred(), deferred()];
	const followerGates = [deferred(), deferred()];
	const followerJobs = keys.map((key, index) => scheduler.enqueue(async () => {
		followerStarts[index].resolve();
		await followerGates[index].promise;
		return index;
	}, { key, owner: `follower-${index}` }));

	await Promise.all(timedJobs.map((job) => assert.rejects(
		job,
		schedulerError(RELAY_SCHEDULER_ERROR_CODES.OPERATION_TIMEOUT, 504, 9),
	)));
	const timeoutReasons = await Promise.all(aborts.map(({ promise }) => promise));
	assert.equal(timeoutReasons.every((reason) => reason.code === RELAY_SCHEDULER_ERROR_CODES.OPERATION_TIMEOUT), true);
	assert.equal(scheduler.activeCount, 2);
	assert.equal(scheduler.queuedCount, 2);
	assert.equal(scheduler.metrics.blockedQueuedCount, 2);

	cleanups[0].resolve();
	await followerStarts[0].promise;
	assert.deepEqual(scheduler.activeOwners, ["follower-0", "timed-1"]);
	assert.equal(scheduler.queuedCount, 1);
	assert.equal(scheduler.metrics.blockedQueuedCount, 1);
	followerGates[0].resolve();
	cleanups[1].resolve();
	await followerStarts[1].promise;
	followerGates[1].resolve();
	assert.deepEqual(await Promise.all(followerJobs), [0, 1]);
	assert.equal(scheduler.activeCount, 0);
	await scheduler.close();
});

test("rejects invalid maxConcurrency while preserving the default capacity", async () => {
	assert.throws(
		() => new RelayScheduler({ maxConcurrency: 0 }),
		/maxConcurrency must be a safe integer greater than or equal to 1/,
	);
	assert.throws(
		() => new RelayScheduler({ maxConcurrency: 1.5 }),
		/maxConcurrency must be a safe integer greater than or equal to 1/,
	);
	const scheduler = new RelayScheduler();
	assert.equal(scheduler.capacity, 1);
	assert.equal(scheduler.activeCount, 0);
	assert.deepEqual(scheduler.activeOwners, []);
	await scheduler.close();
});
