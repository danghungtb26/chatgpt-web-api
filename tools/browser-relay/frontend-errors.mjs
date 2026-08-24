const transientFrontendPatterns = Object.freeze([
	/^ChatGPT\s+暫時遇到問題(?:[。.!！\s]|$)/iu,
	/^ChatGPT\s+(?:is\s+)?temporarily\s+(?:unavailable|experiencing\s+(?:an?\s+)?issue)/iu,
	/^Something\s+went\s+wrong(?:[.!\s]|$)/iu,
	/^出了點問題(?:[。.!！\s]|$)/u,
]);

export function isTransientFrontendErrorText(value) {
	const normalized = String(value || "").trim().replace(/\s+/gu, " ");
	if (!normalized || normalized.length > 500) return false;
	return transientFrontendPatterns.some((pattern) => pattern.test(normalized));
}
