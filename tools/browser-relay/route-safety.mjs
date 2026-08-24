export function safeRouteErrorMessage(error) {
	let message = error instanceof Error ? error.message : String(error || "unknown route failure");
	message = message
		.replace(/((?:openai-sentinel-(?:chat-requirements|proof|turnstile)-token|x-conduit-token|authorization|cookie|set-cookie|chatgpt-account-id|oai-device-id|oai-session-id)\s*:\s*)[^\r\n]+/gi, "$1[redacted]")
		.replace(/Bearer\s+[A-Za-z0-9._~+/=-]+/gi, "Bearer [redacted]")
		.replace(/[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}/g, "[redacted-token]")
		.split(/\r?\n/, 1)[0]
		.trim();
	return (message || "unknown route failure").slice(0, 1000);
}

export function markRetryUnsafe(error) {
	const value = error instanceof Error ? error : new Error(String(error || "browser operation failed"));
	Object.defineProperty(value, "retrySafe", { configurable: true, value: false });
	return value;
}

export function createRouteFailureSignal(options = {}) {
	const retrySafe = typeof options.retrySafe === "function" ? options.retrySafe : () => true;
	let rejectFailure;
	let closed = false;
	const failure = new Promise((_, reject) => { rejectFailure = reject; });
	void failure.catch(() => {});

	return {
		fail(error) {
			if (closed) return false;
			closed = true;
			const failureError = new Error(`route handler failed: ${safeRouteErrorMessage(error)}`);
			failureError.code = "browser_route_failed";
			if (!retrySafe()) markRetryUnsafe(failureError);
			rejectFailure(failureError);
			return true;
		},
		race(operation) {
			const operationPromise = Promise.resolve().then(operation);
			return Promise.race([operationPromise, failure]);
		},
		close() {
			closed = true;
		},
	};
}
