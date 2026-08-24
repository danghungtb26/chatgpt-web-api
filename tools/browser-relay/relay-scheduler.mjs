export const RELAY_SCHEDULER_ERROR_CODES = Object.freeze({
	QUEUE_FULL: "relay_queue_full",
	ENQUEUE_TIMEOUT: "relay_enqueue_timeout",
	OPERATION_TIMEOUT: "relay_operation_timeout",
	ABORTED: "relay_job_aborted",
	DRAINING: "relay_scheduler_draining",
	CLOSED: "relay_scheduler_closed",
});

const errorDefinitions = Object.freeze({
	[RELAY_SCHEDULER_ERROR_CODES.QUEUE_FULL]: Object.freeze({
		message: "Browser relay queue is full.",
		status: 503,
	}),
	[RELAY_SCHEDULER_ERROR_CODES.ENQUEUE_TIMEOUT]: Object.freeze({
		message: "Browser relay request expired while waiting in the queue.",
		status: 503,
	}),
	[RELAY_SCHEDULER_ERROR_CODES.OPERATION_TIMEOUT]: Object.freeze({
		message: "Browser relay operation timed out.",
		status: 504,
	}),
	[RELAY_SCHEDULER_ERROR_CODES.ABORTED]: Object.freeze({
		message: "Browser relay request was cancelled.",
		status: 499,
		retryAfter: 0,
	}),
	[RELAY_SCHEDULER_ERROR_CODES.DRAINING]: Object.freeze({
		message: "Browser relay scheduler is draining.",
		status: 503,
	}),
	[RELAY_SCHEDULER_ERROR_CODES.CLOSED]: Object.freeze({
		message: "Browser relay scheduler is closed.",
		status: 503,
	}),
});

export class RelaySchedulerError extends Error {
	constructor(code, { retryAfter = 1 } = {}) {
		const definition = errorDefinitions[code];
		if (!definition) throw new TypeError("Unknown relay scheduler error code.");
		super(definition.message);
		this.name = "RelaySchedulerError";
		this.code = code;
		this.status = definition.status;
		this.retryAfter = definition.retryAfter ?? retryAfter;
	}

	toJSON() {
		return {
			name: this.name,
			code: this.code,
			status: this.status,
			retryAfter: this.retryAfter,
			message: this.message,
		};
	}
}

function assertInteger(name, value, minimum) {
	if (!Number.isSafeInteger(value) || value < minimum) {
		throw new TypeError(`${name} must be a safe integer greater than or equal to ${minimum}.`);
	}
}

function assertTimeout(name, value) {
	assertInteger(name, value, 1);
	if (value > 2_147_483_647) {
		throw new TypeError(`${name} must not exceed 2147483647 milliseconds.`);
	}
}

function assertAbortSignal(signal) {
	if (signal == null) return;
	if (typeof signal.aborted !== "boolean"
		|| typeof signal.addEventListener !== "function"
		|| typeof signal.removeEventListener !== "function") {
		throw new TypeError("signal must be an AbortSignal.");
	}
}

function clearJobTimer(job, key) {
	if (job[key] == null) return;
	clearTimeout(job[key]);
	job[key] = null;
}

/**
 * A bounded FIFO scheduler for operations that own one of a fixed set of slots.
 *
 * Timing out or cancelling an active request rejects the caller immediately and
 * aborts the operation signal. Ownership is retained until the operation
 * callback actually settles, so a callback doing asynchronous cleanup can never
 * overlap the next operation in that slot. Keyed jobs additionally retain their
 * key reservation through cleanup, ensuring equal keys never run concurrently.
 */
export class RelayScheduler {
	#maxQueueDepth;
	#enqueueTimeoutMs;
	#operationTimeoutMs;
	#retryAfter;
	#maxCapacity;
	#capacity;
	#queue = [];
	#slots;
	#activeCount = 0;
	#activeKeys = new Set();
	#state = "open";
	#nextJobId = 1;
	#closedPromise;
	#resolveClosed;

	constructor({
		maxConcurrency = 1,
		maxQueueDepth = 32,
		enqueueTimeoutMs = 30_000,
		operationTimeoutMs = 120_000,
		retryAfter = 1,
	} = {}) {
		assertInteger("maxConcurrency", maxConcurrency, 1);
		assertInteger("maxQueueDepth", maxQueueDepth, 0);
		assertTimeout("enqueueTimeoutMs", enqueueTimeoutMs);
		assertTimeout("operationTimeoutMs", operationTimeoutMs);
		assertInteger("retryAfter", retryAfter, 0);
		this.#maxCapacity = maxConcurrency;
		this.#capacity = maxConcurrency;
		this.#slots = new Array(maxConcurrency).fill(null);
		this.#maxQueueDepth = maxQueueDepth;
		this.#enqueueTimeoutMs = enqueueTimeoutMs;
		this.#operationTimeoutMs = operationTimeoutMs;
		this.#retryAfter = retryAfter;
		this.#closedPromise = new Promise((resolve) => {
			this.#resolveClosed = resolve;
		});
	}

	get state() {
		return this.#state;
	}

	get queuedCount() {
		return this.#queue.length;
	}

	get activeCount() {
		return this.#activeCount;
	}

	get capacity() {
		return this.#capacity;
	}

	get maxCapacity() {
		return this.#maxCapacity;
	}

	/**
	 * Change the effective concurrency without interrupting active work.
	 *
	 * Shrinking below activeCount lets current owners finish and prevents new
	 * starts until usage is below the new limit. Expanding immediately pumps
	 * already accepted work into the newly available slots.
	 */
	setCapacity(capacity) {
		assertInteger("capacity", capacity, 1);
		if (capacity > this.#maxCapacity) {
			throw new TypeError(`capacity must not exceed maxConcurrency (${this.#maxCapacity}).`);
		}
		if (capacity === this.#capacity) return this.snapshot();
		this.#capacity = capacity;
		this.#pump();
		return this.snapshot();
	}

	/**
	 * Compatibility view of the lowest numbered occupied slot. With the default
	 * maxConcurrency=1 this has exactly the original activeOwner semantics.
	 */
	get activeOwner() {
		for (const job of this.#slots) {
			if (job) return job.owner;
		}
		return null;
	}

	/** Active owners ordered by their fixed slot number. */
	get activeOwners() {
		return Object.freeze(this.#slots.flatMap((job) => job ? [job.owner] : []));
	}

	get size() {
		return this.#queue.length + this.#activeCount;
	}

	/** A key- and owner-free state snapshot suitable for health/metrics output. */
	snapshot() {
		const activeSlots = [];
		let keyedActiveCount = 0;
		for (let slot = 0; slot < this.#slots.length; slot += 1) {
			const job = this.#slots[slot];
			if (!job) continue;
			activeSlots.push(slot);
			if (job.hasKey) keyedActiveCount += 1;
		}
		let keyedQueuedCount = 0;
		let blockedQueuedCount = 0;
		for (const job of this.#queue) {
			if (!job.hasKey) continue;
			keyedQueuedCount += 1;
			if (this.#activeKeys.has(job.key)) blockedQueuedCount += 1;
		}
		return Object.freeze({
			state: this.#state,
			capacity: this.#capacity,
			maxCapacity: this.#maxCapacity,
			activeCount: this.#activeCount,
			activeSlots: Object.freeze(activeSlots),
			availableCapacity: Math.max(0, this.#capacity - this.#activeCount),
			queuedCount: this.#queue.length,
			size: this.size,
			keyedActiveCount,
			keyedQueuedCount,
			blockedQueuedCount,
		});
	}

	get metrics() {
		return this.snapshot();
	}

	isActiveOwner(ownership) {
		return ownership != null && this.#slots.some((job) => job?.ownership === ownership);
	}

	enqueue(operation, {
		signal = null,
		owner,
		key = null,
		enqueueTimeoutMs = this.#enqueueTimeoutMs,
		operationTimeoutMs = this.#operationTimeoutMs,
	} = {}) {
		if (typeof operation !== "function") throw new TypeError("operation must be a function.");
		assertAbortSignal(signal);
		assertTimeout("enqueueTimeoutMs", enqueueTimeoutMs);
		assertTimeout("operationTimeoutMs", operationTimeoutMs);

		if (this.#state !== "open") {
			const code = this.#state === "draining"
				? RELAY_SCHEDULER_ERROR_CODES.DRAINING
				: RELAY_SCHEDULER_ERROR_CODES.CLOSED;
			return Promise.reject(this.#error(code));
		}
		if (signal?.aborted) {
			return Promise.reject(this.#error(RELAY_SCHEDULER_ERROR_CODES.ABORTED));
		}
		const hasKey = key !== null && key !== undefined;
		const availableSlot = this.#availableSlot(hasKey, key);
		if (availableSlot < 0 && this.#queue.length >= this.#maxQueueDepth) {
			return Promise.reject(this.#error(RELAY_SCHEDULER_ERROR_CODES.QUEUE_FULL));
		}

		const id = this.#nextJobId++;
		const ownership = Object.freeze({ id });
		let resolveResult;
		let rejectResult;
		const result = new Promise((resolve, reject) => {
			resolveResult = resolve;
			rejectResult = reject;
		});
		const job = {
			id,
			operation,
			owner: owner === undefined ? id : owner,
			key,
			hasKey,
			ownership,
			externalSignal: signal,
			enqueueTimeoutMs,
			operationTimeoutMs,
			resolveResult,
			rejectResult,
			publicSettled: false,
			state: "created",
			enqueueTimer: null,
			operationTimer: null,
			abortListener: null,
			controller: null,
			operationStarted: false,
			slot: null,
		};

		if (signal) {
			job.abortListener = () => this.#cancel(job);
			signal.addEventListener("abort", job.abortListener, { once: true });
			if (signal.aborted) {
				this.#cancel(job);
				return result;
			}
		}

		if (availableSlot >= 0) {
			this.#start(job, availableSlot);
		} else {
			this.#enqueueJob(job);
		}
		return result;
	}

	/** Reject new jobs, run every already accepted job, then close. */
	drain() {
		if (this.#state === "open") this.#state = "draining";
		this.#pump();
		return this.#closedPromise;
	}

	/** Reject queued jobs and abort active jobs, retaining every slot until cleanup settles. */
	close() {
		if (this.#state === "closed") return this.#closedPromise;
		this.#state = "closed";
		const closeError = this.#error(RELAY_SCHEDULER_ERROR_CODES.CLOSED);
		for (const job of this.#queue.splice(0)) {
			this.#settleRejected(job, closeError);
			this.#detach(job);
			job.state = "settled";
		}
		for (const job of [...this.#slots]) {
			if (job) this.#rejectActive(job, closeError);
		}
		this.#finishClosed();
		return this.#closedPromise;
	}

	#error(code) {
		return new RelaySchedulerError(code, { retryAfter: this.#retryAfter });
	}

	#availableSlot(hasKey, key) {
		if (this.#activeCount >= this.#capacity) return -1;
		if (hasKey && this.#activeKeys.has(key)) return -1;
		return this.#firstOpenSlot();
	}

	#firstOpenSlot() {
		for (let slot = 0; slot < this.#capacity; slot += 1) {
			if (this.#slots[slot] === null) return slot;
		}
		return -1;
	}

	#enqueueJob(job) {
		job.state = "queued";
		this.#queue.push(job);
		job.enqueueTimer = setTimeout(() => {
			this.#rejectQueued(job, this.#error(RELAY_SCHEDULER_ERROR_CODES.ENQUEUE_TIMEOUT));
		}, job.enqueueTimeoutMs);
	}

	#start(job, slot) {
		if (this.#slots[slot] !== null) throw new Error("Relay scheduler slot is already occupied.");
		if (job.hasKey && this.#activeKeys.has(job.key)) throw new Error("Relay scheduler key is already active.");
		job.state = "active";
		clearJobTimer(job, "enqueueTimer");
		job.controller = new AbortController();
		job.slot = slot;
		this.#slots[slot] = job;
		this.#activeCount += 1;
		if (job.hasKey) this.#activeKeys.add(job.key);
		job.operationTimer = setTimeout(() => {
			this.#rejectActive(job, this.#error(RELAY_SCHEDULER_ERROR_CODES.OPERATION_TIMEOUT));
		}, job.operationTimeoutMs);
		queueMicrotask(() => this.#invoke(job));
	}

	#invoke(job) {
		if (!this.isActiveOwner(job.ownership) || job.controller.signal.aborted) return;
		job.operationStarted = true;
		const context = Object.freeze({
			signal: job.controller.signal,
			owner: job.owner,
			ownership: job.ownership,
			slot: job.slot,
			isActiveOwner: () => this.isActiveOwner(job.ownership),
		});
		let operationResult;
		try {
			operationResult = job.operation(context);
		} catch (error) {
			this.#complete(job, false, error);
			return;
		}
		Promise.resolve(operationResult).then(
			(value) => this.#complete(job, true, value),
			(error) => this.#complete(job, false, error),
		);
	}

	#complete(job, succeeded, value) {
		if (!this.isActiveOwner(job.ownership)) return;
		if (!job.publicSettled) {
			if (succeeded) this.#settleResolved(job, value);
			else this.#settleRejected(job, value);
		}
		this.#release(job);
	}

	#cancel(job) {
		const error = this.#error(RELAY_SCHEDULER_ERROR_CODES.ABORTED);
		if (job.state === "queued") {
			this.#rejectQueued(job, error);
			return;
		}
		if (job.state === "active" && this.isActiveOwner(job.ownership)) {
			this.#rejectActive(job, error);
			return;
		}
		if (job.state === "created") {
			job.state = "settled";
			this.#settleRejected(job, error);
			this.#detach(job);
		}
	}

	#rejectQueued(job, error) {
		if (job.state !== "queued") return;
		const index = this.#queue.indexOf(job);
		if (index < 0) return;
		this.#queue.splice(index, 1);
		job.state = "settled";
		this.#settleRejected(job, error);
		this.#detach(job);
		this.#pump();
	}

	#rejectActive(job, error) {
		if (!this.isActiveOwner(job.ownership)) return;
		this.#settleRejected(job, error);
		if (!job.controller.signal.aborted) job.controller.abort(error);
		if (!job.operationStarted) this.#release(job);
	}

	#settleResolved(job, value) {
		if (job.publicSettled) return;
		job.publicSettled = true;
		job.resolveResult(value);
	}

	#settleRejected(job, error) {
		if (job.publicSettled) return;
		job.publicSettled = true;
		job.rejectResult(error);
	}

	#release(job) {
		if (!this.isActiveOwner(job.ownership)) return;
		const slot = job.slot;
		this.#detach(job);
		job.state = "settled";
		this.#slots[slot] = null;
		this.#activeCount -= 1;
		if (job.hasKey) this.#activeKeys.delete(job.key);
		job.slot = null;
		this.#pump();
	}

	#detach(job) {
		clearJobTimer(job, "enqueueTimer");
		clearJobTimer(job, "operationTimer");
		if (job.externalSignal && job.abortListener) {
			job.externalSignal.removeEventListener("abort", job.abortListener);
			job.abortListener = null;
		}
	}

	#pump() {
		if (this.#state !== "closed") {
			while (this.#activeCount < this.#capacity && this.#queue.length > 0) {
				const queueIndex = this.#queue.findIndex((job) => !job.hasKey || !this.#activeKeys.has(job.key));
				if (queueIndex < 0) break;
				const slot = this.#firstOpenSlot();
				if (slot < 0) break;
				const [job] = this.#queue.splice(queueIndex, 1);
				this.#start(job, slot);
			}
		}
		if (this.#state === "draining" && this.#activeCount === 0 && this.#queue.length === 0) {
			this.#state = "closed";
		}
		if (this.#state === "closed") this.#finishClosed();
	}

	#finishClosed() {
		if (this.#activeCount === 0 && this.#queue.length === 0) this.#resolveClosed();
	}
}

export { RelayScheduler as BoundedRelayScheduler };
