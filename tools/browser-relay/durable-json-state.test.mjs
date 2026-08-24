import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { DebouncedDurableJSONState, readDurableJSONState } from "./durable-json-state.mjs";

test("atomically persists the newest scheduled credential-free state", async (t) => {
	const directory = fs.mkdtempSync(path.join(os.tmpdir(), "gptweb2api-durable-state-"));
	t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
	const filePath = path.join(directory, "state.json");
	const store = new DebouncedDurableJSONState(filePath, { delayMs: 60_000 });
	store.schedule({ schema_version: 1, total: 1 });
	store.schedule(() => ({ schema_version: 1, total: 2 }));
	await store.flush();
	assert.deepEqual(readDurableJSONState(filePath), { schema_version: 1, total: 2 });
	assert.deepEqual(fs.readdirSync(directory), ["state.json"]);
});

test("returns null for missing state and rejects malformed or oversized state", (t) => {
	const directory = fs.mkdtempSync(path.join(os.tmpdir(), "gptweb2api-durable-state-"));
	t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
	const filePath = path.join(directory, "state.json");
	assert.equal(readDurableJSONState(filePath), null);
	fs.writeFileSync(filePath, "not-json", "utf8");
	assert.throws(() => readDurableJSONState(filePath), /JSON/);
	fs.writeFileSync(filePath, "12345", "utf8");
	assert.throws(() => readDurableJSONState(filePath, { maxBytes: 4 }), /size limit/);
});
