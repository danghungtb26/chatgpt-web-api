function normalizedText(value) {
	return String(value ?? "").replace(/\r\n?/gu, "\n");
}

async function matchesComposerText(prompt, expected) {
	const values = await prompt.evaluate((element) => ({
		value: typeof element.value === "string" ? element.value : null,
		innerText: typeof element.innerText === "string" ? element.innerText : null,
		textContent: typeof element.textContent === "string" ? element.textContent : null,
	})).catch(() => null);
	if (!values) return false;
	const wanted = normalizedText(expected);
	return [values.value, values.innerText, values.textContent]
		.some((value) => value != null && normalizedText(value) === wanted);
}

async function clearComposer(page, prompt) {
	await prompt.click();
	await page.keyboard.press(process.platform === "darwin" ? "Meta+A" : "Control+A");
	await page.keyboard.press("Backspace");
}

export async function fillRichComposer(page, prompt, text) {
	await clearComposer(page, prompt);
	try {
		await page.keyboard.insertText(text);
		if (await matchesComposerText(prompt, text)) return "insert_text";
	} catch {
		// Fall through to native sequential events for frontend variants that reject insertText.
	}
	await clearComposer(page, prompt);
	await prompt.pressSequentially(text);
	return "sequential_fallback";
}
