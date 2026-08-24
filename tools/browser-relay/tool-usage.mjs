const TOOL_NAME_ALIASES = new Map([
	["python", "python"],
	["code_interpreter", "python"],
	["pythoncaascottool", "python"],
	["file_search", "file_search"],
	["filesearch", "file_search"],
	["web.run", "web_search"],
	["web_search", "web_search"],
	["websearch", "web_search"],
]);

// Only return a small, protocol-owned canonical name. Raw internal names,
// arguments, code, output, file paths, and identifiers never cross the relay.
export function canonicalToolName(value) {
	if (typeof value !== "string") return "";
	return TOOL_NAME_ALIASES.get(value.trim().toLowerCase()) || "";
}

export function canonicalToolsUsed(values) {
	if (!Array.isArray(values) && !(values instanceof Set)) return [];
	const tools = [];
	const seen = new Set();
	for (const value of values) {
		const name = canonicalToolName(value);
		if (!name || seen.has(name)) continue;
		seen.add(name);
		tools.push(name);
	}
	return tools;
}
