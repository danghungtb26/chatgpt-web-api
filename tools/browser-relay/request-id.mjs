const requestIDPattern = /^req_[A-Za-z0-9_-]{1,128}$/;

export function normalizeRequestID(value) {
	if (typeof value !== "string") return null;
	const requestID = value.trim();
	return requestIDPattern.test(requestID) ? requestID : null;
}
