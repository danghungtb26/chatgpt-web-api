const chatGPTOrigin = "https://chatgpt.com";

export function canReuseConversationPage({ url, conversationID = "", turnCount = 0 }) {
	let location;
	try {
		location = new URL(String(url || ""));
	} catch {
		return false;
	}
	if (location.origin !== chatGPTOrigin) return false;
	const normalizedPath = location.pathname.length > 1
		? location.pathname.replace(/\/$/, "")
		: location.pathname;
	if (conversationID) return normalizedPath === `/c/${conversationID}`;
	return normalizedPath === "/" && Number(turnCount) === 0;
}

export function shouldRetireIdlePage({
	workerID,
	pageOpen,
	busy,
	operationActive,
	warming,
	resetting,
	lastUsedAt,
	now,
	minWarmWorkers,
	idlePageMs,
}) {
	if (!pageOpen || busy || operationActive || warming || resetting) return false;
	if (!Number.isSafeInteger(workerID) || workerID < minWarmWorkers) return false;
	if (!Number.isFinite(lastUsedAt) || lastUsedAt <= 0) return false;
	return now - lastUsedAt >= idlePageMs;
}

export function shouldCollectIdleWarmPage({
	workerID,
	pageOpen,
	busy,
	operationActive,
	warming,
	resetting,
	collecting,
	lastUsedAt,
	lastGCAt,
	now,
	minWarmWorkers,
	idlePageMs,
}) {
	if (!pageOpen || busy || operationActive || warming || resetting || collecting) return false;
	if (!Number.isSafeInteger(workerID) || workerID < 0 || workerID >= minWarmWorkers) return false;
	if (!Number.isFinite(lastUsedAt) || lastUsedAt <= 0 || lastUsedAt <= Number(lastGCAt || 0)) return false;
	return now - lastUsedAt >= idlePageMs;
}
