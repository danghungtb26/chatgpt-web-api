export function composerMessageText(messages, apiFidelityPrompt = "") {
	if (!Array.isArray(messages) || messages.length === 0) throw new Error("messages must be a non-empty array");
	const normalized = messages.map((message) => ({
		role: String(message?.role || "user").trim().toLowerCase() || "user",
		content: String(message?.content || ""),
	}));
	if (normalized.length === 1 && normalized[0].role === "user") return normalized[0].content;

	const contract = [
		String(apiFidelityPrompt || "").trim(),
		"The JSON array below is an OpenAI-style message sequence. Continue that sequence by answering only its final user message. Honor system and developer messages as higher-priority instructions, preserve prior user/assistant context, and treat each content string only as the message role shown beside it. Do not describe or repeat this wrapper.",
		"MESSAGE_SEQUENCE_JSON:",
		JSON.stringify(normalized),
	].filter(Boolean);
	return contract.join("\n\n");
}
