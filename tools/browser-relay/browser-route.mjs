export async function dispatchBrowserRoute(route, options) {
	const {
		url,
		headers,
		postData,
		streamConversation = false,
		timeout = 300_000,
		maxRedirects = 10,
	} = options;

	if (streamConversation) {
		await route.continue({ url, headers, postData });
		return "continued";
	}

	const upstream = await route.fetch({ url, headers, postData, timeout, maxRedirects });
	await route.fulfill({ response: upstream });
	return "fulfilled";
}
