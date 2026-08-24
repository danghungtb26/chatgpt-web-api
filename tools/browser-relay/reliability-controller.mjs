export const RELIABILITY_FAILURE_KINDS = Object.freeze({
	UPSTREAM_TRANSIENT: "upstream_transient",
	OPERATION_TIMEOUT: "operation_timeout",
	RELAY_INTERNAL: "relay_internal",
	LOCAL_OVERLOAD: "local_overload",
});

const knownFailureKinds = new Set(Object.values(RELIABILITY_FAILURE_KINDS));

function assertInteger(name, value, minimum, maximum = Number.MAX_SAFE_INTEGER) {
	if (!Number.isSafeInteger(value) || value < minimum || value > maximum) {
		throw new TypeError(`${name} must be a safe integer between ${minimum} and ${maximum}.`);
	}
}

function assertNow(now) {
	if (!Number.isFinite(now) || now < 0) throw new TypeError("now must be a finite non-negative number.");
}

/**
 * Tracks a bounded availability window and applies conservative concurrency
 * control after failures. It never retries work; callers retain ownership of
 * replay safety and use this class only for admission pacing and observability.
 */
export class ReliabilityController {
	#maxConcurrency;
	#stableConcurrency;
	#throttledConcurrency;
	#degradedConcurrency;
	#cooldownMs;
	#recoverySuccesses;
	#throttledCooldownMs;
	#throttledRecoverySuccesses;
	#activeRecoverySuccessesRequired;
	#degradedMinIntervalMs;
	#throttledMinIntervalMs;
	#hardDegradeFailureThreshold;
	#hardDegradeWindowMs;
	#recentAdaptiveFailures = [];
	#activeMinIntervalMs = 0;
	#targetFailurePPM;
	#capacity;
	#state = "stable";
	#degradedUntil = 0;
	#nextStartAt = 0;
	#consecutiveRecoverySuccesses = 0;
	#window;
	#windowIndex = 0;
	#sampleSize = 0;
	#rollingFailures = 0;
	#totalOutcomes = 0;
	#totalSuccesses = 0;
	#totalFailures = 0;
	#failureCounts;
	#lastFailureAt = null;
	#lastTransitionAt = null;

	constructor({
		maxConcurrency = 1,
		stableConcurrency = Math.min(2, maxConcurrency),
		throttledConcurrency = stableConcurrency > 2 ? stableConcurrency - 1 : stableConcurrency,
		degradedConcurrency = 1,
		cooldownMs = 120_000,
		recoverySuccesses = 8,
		throttledCooldownMs = Math.min(15_000, cooldownMs),
		throttledRecoverySuccesses = Math.min(2, recoverySuccesses),
		degradedMinIntervalMs = 30_000,
		throttledMinIntervalMs = Math.min(1_000, degradedMinIntervalMs),
		hardDegradeFailureThreshold = 2,
		hardDegradeWindowMs = 60_000,
		windowSize = 10_000,
		targetFailurePPM = 100,
		initialState = null,
		restoreControlState = false,
	} = {}) {
		assertInteger("maxConcurrency", maxConcurrency, 1, 16);
		assertInteger("stableConcurrency", stableConcurrency, 1, maxConcurrency);
		assertInteger("degradedConcurrency", degradedConcurrency, 1, stableConcurrency);
		assertInteger("throttledConcurrency", throttledConcurrency, degradedConcurrency, stableConcurrency);
		assertInteger("cooldownMs", cooldownMs, 0, 86_400_000);
		assertInteger("recoverySuccesses", recoverySuccesses, 1, 1_000_000);
		assertInteger("throttledCooldownMs", throttledCooldownMs, 0, cooldownMs);
		assertInteger("throttledRecoverySuccesses", throttledRecoverySuccesses, 1, recoverySuccesses);
		assertInteger("degradedMinIntervalMs", degradedMinIntervalMs, 0, 3_600_000);
		assertInteger("throttledMinIntervalMs", throttledMinIntervalMs, 0, degradedMinIntervalMs);
		assertInteger("hardDegradeFailureThreshold", hardDegradeFailureThreshold, 1, 1_000);
		assertInteger("hardDegradeWindowMs", hardDegradeWindowMs, 1, 3_600_000);
		assertInteger("windowSize", windowSize, 1, 1_000_000);
		assertInteger("targetFailurePPM", targetFailurePPM, 0, 1_000_000);
		if (typeof restoreControlState !== "boolean") throw new TypeError("restoreControlState must be a boolean.");
		this.#maxConcurrency = maxConcurrency;
		this.#stableConcurrency = stableConcurrency;
		this.#throttledConcurrency = throttledConcurrency;
		this.#degradedConcurrency = degradedConcurrency;
		this.#cooldownMs = cooldownMs;
		this.#recoverySuccesses = recoverySuccesses;
		this.#throttledCooldownMs = throttledCooldownMs;
		this.#throttledRecoverySuccesses = throttledRecoverySuccesses;
		this.#activeRecoverySuccessesRequired = recoverySuccesses;
		this.#degradedMinIntervalMs = degradedMinIntervalMs;
		this.#throttledMinIntervalMs = throttledMinIntervalMs;
		this.#hardDegradeFailureThreshold = hardDegradeFailureThreshold;
		this.#hardDegradeWindowMs = hardDegradeWindowMs;
		this.#targetFailurePPM = targetFailurePPM;
		this.#capacity = stableConcurrency;
		this.#window = new Uint8Array(windowSize);
		this.#failureCounts = Object.fromEntries([...knownFailureKinds].map((kind) => [kind, 0]));
		if (initialState != null) this.#restoreState(initialState, performance.now(), restoreControlState);
	}

	get capacity() {
		return this.#capacity;
	}

	get maxConcurrency() {
		return this.#maxConcurrency;
	}

	get state() {
		return this.#state;
	}

	/** Reserve the next degraded-mode start and return its required delay. */
	reserveStart(now = performance.now()) {
		assertNow(now);
		if (this.#state === "stable" || this.#activeMinIntervalMs === 0) return 0;
		const reservedAt = Math.max(now, this.#nextStartAt);
		this.#nextStartAt = reservedAt + this.#activeMinIntervalMs;
		return Math.max(0, Math.ceil(reservedAt - now));
	}

	recordSuccess(now = performance.now()) {
		assertNow(now);
		this.#appendOutcome(false);
		this.#totalOutcomes += 1;
		this.#totalSuccesses += 1;
		if (this.#state !== "stable") {
			if (now < this.#degradedUntil) {
				this.#consecutiveRecoverySuccesses = 0;
			} else {
				this.#consecutiveRecoverySuccesses += 1;
				if (this.#consecutiveRecoverySuccesses >= this.#activeRecoverySuccessesRequired) {
					this.#state = "stable";
					this.#capacity = this.#stableConcurrency;
					this.#consecutiveRecoverySuccesses = 0;
					this.#activeRecoverySuccessesRequired = this.#recoverySuccesses;
					this.#nextStartAt = 0;
					this.#activeMinIntervalMs = 0;
					this.#lastTransitionAt = now;
				}
			}
		}
		return this.snapshot(now);
	}

	/** Enter degraded admission mode without counting a user-visible outcome. */
	degrade(now = performance.now()) {
		assertNow(now);
		const transitioned = this.#state !== "degraded";
		this.#state = "degraded";
		this.#capacity = this.#degradedConcurrency;
		this.#degradedUntil = Math.max(this.#degradedUntil, now + this.#cooldownMs);
		this.#nextStartAt = Math.max(this.#nextStartAt, now + this.#degradedMinIntervalMs);
		this.#activeMinIntervalMs = this.#degradedMinIntervalMs;
		this.#activeRecoverySuccessesRequired = this.#recoverySuccesses;
		this.#consecutiveRecoverySuccesses = 0;
		if (transitioned) this.#lastTransitionAt = now;
		return this.snapshot(now);
	}

	/** Softly reduce capacity after a transient failure hidden by a successful retry. */
	throttle(now = performance.now()) {
		assertNow(now);
		if (this.#state === "degraded") return this.snapshot(now);
		const transitioned = this.#state !== "throttled";
		this.#state = "throttled";
		this.#capacity = this.#throttledConcurrency;
		this.#degradedUntil = Math.max(this.#degradedUntil, now + this.#throttledCooldownMs);
		this.#nextStartAt = Math.max(this.#nextStartAt, now + this.#throttledMinIntervalMs);
		this.#activeMinIntervalMs = this.#throttledMinIntervalMs;
		this.#activeRecoverySuccessesRequired = this.#throttledRecoverySuccesses;
		this.#consecutiveRecoverySuccesses = 0;
		if (transitioned) this.#lastTransitionAt = now;
		return this.snapshot(now);
	}

	recordFailure({
		kind = RELIABILITY_FAILURE_KINDS.RELAY_INTERNAL,
		degrade = true,
		now = performance.now(),
	} = {}) {
		assertNow(now);
		if (!knownFailureKinds.has(kind)) throw new TypeError("kind must be a known reliability failure kind.");
		if (typeof degrade !== "boolean") throw new TypeError("degrade must be a boolean.");
		this.#recordFailureOutcome(kind, now);
		if (degrade) this.degrade(now);
		return this.snapshot(now);
	}

	/** Count a failure, but enter hard degraded mode only for a short failure burst. */
	recordAdaptiveFailure({
		kind = RELIABILITY_FAILURE_KINDS.RELAY_INTERNAL,
		now = performance.now(),
	} = {}) {
		assertNow(now);
		if (!knownFailureKinds.has(kind)) throw new TypeError("kind must be a known reliability failure kind.");
		this.#recordFailureOutcome(kind, now);
		this.#pruneAdaptiveFailures(now);
		this.#recentAdaptiveFailures.push(now);
		if (this.#recentAdaptiveFailures.length >= this.#hardDegradeFailureThreshold) this.degrade(now);
		else this.throttle(now);
		return this.snapshot(now);
	}

	snapshot(now = performance.now()) {
		assertNow(now);
		this.#pruneAdaptiveFailures(now);
		const rollingFailureRatePPM = this.#sampleSize === 0
			? null
			: Number(((this.#rollingFailures * 1_000_000) / this.#sampleSize).toFixed(3));
		const failureBudget = Math.floor((this.#window.length * this.#targetFailurePPM) / 1_000_000);
		const evaluable = this.#sampleSize === this.#window.length;
		return Object.freeze({
			state: this.#state,
			capacity: this.#capacity,
			stable_concurrency: this.#stableConcurrency,
			throttled_concurrency: this.#throttledConcurrency,
			degraded_concurrency: this.#degradedConcurrency,
			max_concurrency: this.#maxConcurrency,
			cooldown_remaining_ms: this.#state === "stable" ? 0 : Math.max(0, Math.ceil(this.#degradedUntil - now)),
			next_start_delay_ms: this.#state === "stable" ? 0 : Math.max(0, Math.ceil(this.#nextStartAt - now)),
			recovery_successes: this.#consecutiveRecoverySuccesses,
			recovery_successes_required: this.#activeRecoverySuccessesRequired,
			hard_degrade_failure_threshold: this.#hardDegradeFailureThreshold,
			hard_degrade_window_ms: this.#hardDegradeWindowMs,
			adaptive_failure_burst_count: this.#recentAdaptiveFailures.length,
			rolling_window_size: this.#window.length,
			rolling_sample_size: this.#sampleSize,
			rolling_failures: this.#rollingFailures,
			rolling_failure_rate_ppm: rollingFailureRatePPM,
			target_failure_rate_ppm: this.#targetFailurePPM,
			window_failure_budget: failureBudget,
			rolling_failure_budget_remaining: failureBudget - this.#rollingFailures,
			slo_evaluable: evaluable,
			slo_met: evaluable ? rollingFailureRatePPM <= this.#targetFailurePPM : null,
			total_outcomes: this.#totalOutcomes,
			total_successes: this.#totalSuccesses,
			total_failures: this.#totalFailures,
			failure_counts: Object.freeze({ ...this.#failureCounts }),
			last_failure_age_ms: this.#lastFailureAt == null ? null : Math.max(0, Math.round(now - this.#lastFailureAt)),
			last_transition_age_ms: this.#lastTransitionAt == null ? null : Math.max(0, Math.round(now - this.#lastTransitionAt)),
		});
	}

	/** Credential-free durable state for exact rolling-window continuity. */
	exportState() {
		return Object.freeze({
			schema_version: 1,
			window_size: this.#window.length,
			window_values: Object.freeze(Array.from(this.#window)),
			window_index: this.#windowIndex,
			sample_size: this.#sampleSize,
			total_outcomes: this.#totalOutcomes,
			total_successes: this.#totalSuccesses,
			total_failures: this.#totalFailures,
			failure_counts: Object.freeze({ ...this.#failureCounts }),
			control_state: this.#state,
		});
	}

	#restoreState(state, now, restoreControlState) {
		if (state == null || typeof state !== "object" || Array.isArray(state) || state.schema_version !== 1) {
			throw new TypeError("initialState must use reliability schema version 1.");
		}
		assertInteger("initialState.window_size", state.window_size, 1, 1_000_000);
		if (state.window_size !== this.#window.length) {
			throw new TypeError("initialState window size does not match configured windowSize.");
		}
		if (!Array.isArray(state.window_values) || state.window_values.length !== this.#window.length) {
			throw new TypeError("initialState.window_values must exactly match windowSize.");
		}
		const restoredWindow = new Uint8Array(this.#window.length);
		let restoredRollingFailures = 0;
		for (let index = 0; index < state.window_values.length; index += 1) {
			const value = state.window_values[index];
			if (value !== 0 && value !== 1) throw new TypeError("initialState.window_values may contain only 0 or 1.");
			restoredWindow[index] = value;
			restoredRollingFailures += value;
		}
		for (const name of ["window_index", "sample_size", "total_outcomes", "total_successes", "total_failures"]) {
			assertInteger(`initialState.${name}`, state[name], 0);
		}
		if (state.window_index >= this.#window.length) throw new TypeError("initialState.window_index is out of range.");
		if (state.sample_size > this.#window.length) throw new TypeError("initialState.sample_size is out of range.");
		if (state.sample_size < this.#window.length
			&& state.window_values.slice(state.sample_size).some((value) => value !== 0)) {
			throw new TypeError("initialState contains outcomes outside its partial sample.");
		}
		if (state.sample_size !== Math.min(state.total_outcomes, this.#window.length)) {
			throw new TypeError("initialState sample size is inconsistent with total outcomes.");
		}
		if (state.window_index !== state.total_outcomes % this.#window.length) {
			throw new TypeError("initialState window index is inconsistent with total outcomes.");
		}
		if (state.total_successes + state.total_failures !== state.total_outcomes) {
			throw new TypeError("initialState outcome totals are inconsistent.");
		}
		if (restoredRollingFailures > state.sample_size) {
			throw new TypeError("initialState rolling failures exceed its sample size.");
		}
		if (state.failure_counts == null || typeof state.failure_counts !== "object" || Array.isArray(state.failure_counts)) {
			throw new TypeError("initialState.failure_counts must be an object.");
		}
		const restoredFailureCounts = {};
		let classifiedFailures = 0;
		for (const kind of knownFailureKinds) {
			assertInteger(`initialState.failure_counts.${kind}`, state.failure_counts[kind], 0);
			restoredFailureCounts[kind] = state.failure_counts[kind];
			classifiedFailures += state.failure_counts[kind];
		}
		if (classifiedFailures !== state.total_failures) {
			throw new TypeError("initialState failure classifications are inconsistent.");
		}
		if (!new Set(["stable", "throttled", "degraded"]).has(state.control_state)) {
			throw new TypeError("initialState.control_state must be stable, throttled, or degraded.");
		}

		this.#window = restoredWindow;
		this.#windowIndex = state.window_index;
		this.#sampleSize = state.sample_size;
		this.#rollingFailures = restoredRollingFailures;
		this.#totalOutcomes = state.total_outcomes;
		this.#totalSuccesses = state.total_successes;
		this.#totalFailures = state.total_failures;
		this.#failureCounts = restoredFailureCounts;
		if (restoreControlState && state.control_state === "throttled") this.throttle(now);
		if (restoreControlState && state.control_state === "degraded") this.degrade(now);
	}

	#appendOutcome(failed) {
		if (this.#sampleSize === this.#window.length) {
			this.#rollingFailures -= this.#window[this.#windowIndex];
		} else {
			this.#sampleSize += 1;
		}
		const value = failed ? 1 : 0;
		this.#window[this.#windowIndex] = value;
		this.#rollingFailures += value;
		this.#windowIndex = (this.#windowIndex + 1) % this.#window.length;
	}

	#recordFailureOutcome(kind, now) {
		this.#appendOutcome(true);
		this.#totalOutcomes += 1;
		this.#totalFailures += 1;
		this.#failureCounts[kind] += 1;
		this.#lastFailureAt = now;
	}

	#pruneAdaptiveFailures(now) {
		const cutoff = now - this.#hardDegradeWindowMs;
		this.#recentAdaptiveFailures = this.#recentAdaptiveFailures.filter((failedAt) => failedAt >= cutoff);
	}
}
