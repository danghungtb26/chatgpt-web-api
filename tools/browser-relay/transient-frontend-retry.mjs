export const TRANSIENT_FRONTEND_UNAVAILABLE_CODE = "upstream_frontend_unavailable";

export function isTransientFrontendUnavailable(error) {
	return error != null
		&& error.status === 503
		&& error.code === TRANSIENT_FRONTEND_UNAVAILABLE_CODE;
}

/**
 * Retry exactly once only after the relay has positively classified the
 * official frontend's terminal temporary-unavailability response.
 */
export async function retryTransientFrontendOnce(operation, {
	beforeRetry = async () => {},
	onRetryScheduled = () => {},
	onRetryAttempt = () => {},
	onRetrySuccess = () => {},
	onRetryFailure = () => {},
	onRetryCancelled = () => {},
	canRetry = () => true,
} = {}) {
	if (typeof operation !== "function") throw new TypeError("operation must be a function");
	if (typeof canRetry !== "function") throw new TypeError("canRetry must be a function");
	try {
		return await operation(0);
	} catch (firstError) {
		if (!isTransientFrontendUnavailable(firstError)) throw firstError;
		if (!canRetry(firstError)) throw firstError;
		onRetryScheduled(firstError);
		try {
			await beforeRetry(firstError);
		} catch (cancelError) {
			onRetryCancelled(cancelError);
			throw cancelError;
		}
		onRetryAttempt(firstError);
		try {
			const result = await operation(1);
			onRetrySuccess(result);
			return result;
		} catch (retryError) {
			onRetryFailure(retryError);
			throw retryError;
		}
	}
}
