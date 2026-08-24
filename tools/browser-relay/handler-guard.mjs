import http from "node:http";
import { safeRouteErrorMessage } from "./route-safety.mjs";

const originalCreateServer = http.createServer.bind(http);

function describeError(error) {
	return safeRouteErrorMessage(error);
}

function writeHandlerFailure(response, error) {
	const message = describeError(error);
	process.stderr.write(`embedded frontend handler rejected: ${message}\n`);
	if (!response || response.destroyed || response.writableEnded) return;
	try {
		const body = Buffer.from(JSON.stringify({
			error: message,
			code: "browser_relay_handler_failed",
		}));
		response.writeHead(502, {
			"Content-Type": "application/json",
			"Content-Length": body.length,
		});
		response.end(body);
	} catch (writeError) {
		process.stderr.write(`embedded frontend handler failure response could not be written: ${describeError(writeError)}\n`);
		try { response.destroy(); } catch { /* The socket is already unusable. */ }
	}
}

http.createServer = (...args) => {
	const listenerIndex = args.findLastIndex((value) => typeof value === "function");
	if (listenerIndex < 0) return originalCreateServer(...args);
	const next = [...args];
	const listener = next[listenerIndex];
	next[listenerIndex] = (request, response) => {
		let result;
		try {
			result = listener(request, response);
		} catch (error) {
			writeHandlerFailure(response, error);
			return;
		}
		Promise.resolve(result).catch((error) => writeHandlerFailure(response, error));
	};
	return originalCreateServer(...next);
};

process.on("uncaughtExceptionMonitor", (error, origin) => {
	process.stderr.write(`embedded frontend uncaught exception (${origin}): ${describeError(error)}\n`);
});
