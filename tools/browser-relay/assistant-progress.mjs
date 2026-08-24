function positiveDuration(value, name) {
	if (!Number.isFinite(value) || value <= 0) throw new TypeError(`${name} must be positive`);
	return value;
}

export function assistantProgressFailure({
	now,
	startedAt,
	newTurnSeenAt = null,
	textLength = 0,
	stopControlCount = 0,
	streamMarkerCount = 0,
	networkResponseSeen = false,
	startTimeoutMs,
	emptyTimeoutMs,
	overallTimeoutMs,
}) {
	positiveDuration(startTimeoutMs, "startTimeoutMs");
	positiveDuration(emptyTimeoutMs, "emptyTimeoutMs");
	positiveDuration(overallTimeoutMs, "overallTimeoutMs");
	if (!Number.isFinite(now) || !Number.isFinite(startedAt) || now < startedAt) {
		throw new TypeError("now and startedAt must be monotonic timestamps");
	}

	if (now - startedAt >= overallTimeoutMs) {
		return { phase: "overall", message: "assistant response timed out" };
	}
	if (networkResponseSeen || stopControlCount > 0 || streamMarkerCount > 0) return null;

	if (newTurnSeenAt != null) {
		if (!Number.isFinite(newTurnSeenAt) || newTurnSeenAt < startedAt || newTurnSeenAt > now) {
			throw new TypeError("newTurnSeenAt must be within the operation interval");
		}
		if (textLength === 0 && now - newTurnSeenAt >= emptyTimeoutMs) {
			return { phase: "empty", message: "assistant response remained empty" };
		}
		return null;
	}

	if (now - startedAt >= startTimeoutMs) {
		return { phase: "start", message: "assistant turn did not start" };
	}
	return null;
}
