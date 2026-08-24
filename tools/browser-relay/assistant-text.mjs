const assistantBodySelectors = [
	'[data-assistant-markdown]',
	'[data-message-content]',
	'.markdown',
	'[class*="prose"]',
];

export function normalizeAssistantText(value) {
	return String(value || "")
		.replace(/\r\n?/g, "\n")
		.replace(/[\u200B-\u200D\uFEFF]/g, "")
		.trim();
}

export async function readAssistantText(message) {
	for (const selector of assistantBodySelectors) {
		try {
			const candidates = message.locator(selector);
			if (await candidates.count() === 0) continue;
			const text = normalizeAssistantText(await candidates.first().innerText());
			if (text) return text;
		} catch {
			// The streamed message may replace a candidate while it is being read.
		}
	}

	const fallback = await message.evaluate((element) => {
		const clone = element.cloneNode(true);
		for (const node of clone.querySelectorAll('button,[role="button"],svg,script,style,[aria-hidden="true"],[data-message-attribution],[data-message-actions],[data-assistant-message-actions]')) node.remove();
		return clone.innerText || clone.textContent || "";
	});
	return normalizeAssistantText(fallback);
}
