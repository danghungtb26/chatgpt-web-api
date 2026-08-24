import assert from "node:assert/strict";
import test from "node:test";
import { acceptsRelayStream, BufferedTextPublisher, RelayNDJSONStream } from "./relay-stream.mjs";

function fakeResponse() {
	return {
		status: null,
		headers: null,
		body: "",
		ended: false,
		writeHead(status, headers) { this.status = status; this.headers = headers; },
		flushHeaders() {},
		write(chunk) { this.body += String(chunk); return true; },
		end(chunk = "") { this.body += String(chunk); this.ended = true; },
	};
}

test("recognizes the private loopback stream media type", () => {
	assert.equal(acceptsRelayStream("application/json, application/x-ndjson; q=1"), true);
	assert.equal(acceptsRelayStream("text/event-stream"), false);
});

test("streams deltas and reconciles the exact completed text", () => {
	const response = fakeResponse();
	const stream = new RelayNDJSONStream(response);
	stream.emitText("hello ");
	stream.finish({ text: "hello world", conversation_id: "conv_12345678" });
	assert.equal(response.status, 200);
	assert.equal(response.ended, true);
	assert.deepEqual(response.body.trim().split("\n").map(JSON.parse), [
		{ type: "text_delta", text: "hello " },
		{ type: "text_delta", text: "world" },
		{ type: "done", conversation_id: "conv_12345678" },
	]);
});

test("done events carry only deduplicated canonical tool names", () => {
	const response = fakeResponse();
	const stream = new RelayNDJSONStream(response);
	stream.finish({
		text: "answer",
		conversation_id: "conv_tools_123",
		tools_used: ["python", "PythonCaasCotTool", "../../private/path", "web.run", "web_search"],
	});
	assert.deepEqual(response.body.trim().split("\n").map(JSON.parse), [
		{ type: "text_delta", text: "answer" },
		{ type: "done", conversation_id: "conv_tools_123", tools_used: ["python", "web_search"] },
	]);
});

test("rejects a completed response that rewrites emitted text", () => {
	const response = fakeResponse();
	const stream = new RelayNDJSONStream(response);
	stream.emitText("hello");
	assert.throws(() => stream.finish({ text: "rewritten" }), /diverged/);
	stream.fail({ status: 502, code: "stream_diverged", message: "stream diverged" });
	const lines = response.body.trim().split("\n").map(JSON.parse);
  assert.equal(lines.at(-1).type, "error");
});

test("buffered publisher tolerates tail rewrites but rejects committed rewrites", () => {
	const deltas = [];
	const publisher = new BufferedTextPublisher((delta) => deltas.push(delta), { holdback: 4 });
	assert.equal(publisher.push("hello world").delta, "hello w");
	assert.equal(publisher.push("hello wonderful").diverged, false);
	assert.equal(publisher.finish("hello wonderful").delta, "rful");
	assert.equal(deltas.join(""), "hello wonderful");
	assert.throws(() => publisher.finish("rewritten"), /diverged/);
});

test("buffered publisher bounds pathological model output", () => {
	const publisher = new BufferedTextPublisher(() => {}, { holdback: 2, maxLength: 8 });
	publisher.push("12345678");
	assert.throws(() => publisher.push("123456789"), /exceeded the relay limit/);
});
