import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";
import "./handler-guard.mjs";

async function listen(server) {
	await new Promise((resolve, reject) => {
		server.once("error", reject);
		server.listen(0, "127.0.0.1", resolve);
	});
	return server.address().port;
}

async function close(server) {
	await new Promise((resolve) => server.close(resolve));
}

test("rejected async HTTP handlers return a redacted error without terminating the server", async () => {
	const server = http.createServer(async (request, response) => {
		if (request.url === "/fail") {
			await Promise.resolve();
			throw new Error("fixture async failure\nauthorization: Bearer should-not-leak");
		}
		response.writeHead(200, { "Content-Type": "text/plain" });
		response.end("alive");
	});
	const port = await listen(server);
	try {
		const failed = await fetch(`http://127.0.0.1:${port}/fail`);
		assert.equal(failed.status, 502);
		const failureBody = await failed.json();
		assert.equal(failureBody.code, "browser_relay_handler_failed");
		assert.equal(failureBody.error, "fixture async failure");
		assert.doesNotMatch(JSON.stringify(failureBody), /should-not-leak/);

		const healthy = await fetch(`http://127.0.0.1:${port}/health`);
		assert.equal(healthy.status, 200);
		assert.equal(await healthy.text(), "alive");
	} finally {
		await close(server);
	}
});
