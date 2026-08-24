import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";

const source = fs.readFileSync(new URL("./server.mjs", import.meta.url), "utf8");
const routeTransport = fs.readFileSync(new URL("./browser-route.mjs", import.meta.url), "utf8");
const supervisor = fs.readFileSync(new URL("./supervisor.mjs", import.meta.url), "utf8");
const guardedEntry = fs.readFileSync(new URL("./guarded-server.mjs", import.meta.url), "utf8");
const handlerGuard = fs.readFileSync(new URL("./handler-guard.mjs", import.meta.url), "utf8");
const packageDocument = JSON.parse(fs.readFileSync(new URL("./package.json", import.meta.url), "utf8"));

test("browser conversations stream through the page while short routes retain fetch and fulfill", () => {
assert.match(source, /configureChatGPTServiceWorker/);
assert.match(source, /headers\.set\("authorization", `Bearer \$\{current\.accessToken\}`\)/);
assert.doesNotMatch(source, /serviceWorkers: "block"/);
assert.match(source, /target === request\.url\(\) && !backendPath/);
assert.match(source, /#mobile-composer-prompt/);
assert.match(source, /button\[type=\\?"submit\\?"\]/);
assert.match(source, /li\[data-message-role=\\?"assistant\\?"\]/);
	assert.match(source, /dispatchBrowserRoute\(route, \{ url: target, headers, postData, streamConversation \}\)/);
	assert.match(source, /const streamConversation = Boolean\(/);
	assert.match(routeTransport, /await route\.continue\(\{ url, headers, postData \}\)/);
	assert.match(routeTransport, /const upstream = await route\.fetch\(/);
	assert.match(routeTransport, /await route\.fulfill\(\{ response: upstream \}\)/);
	assert.doesNotMatch(source, /const upstream = await route\.fetch\(/);
	assert.match(source, /if \(!headers\["oai-session-id"\]\) headers\["oai-session-id"\] = browserSessionID/);
	assert.match(source, /auth\.accountID && accountHeaderEnabled/);
	assert.match(source, /result\.status === 401 && accountHeaderEnabled && credentials\(\)\.accountID/);
	assert.match(source, /account_header_mode: accountHeaderEnabled \? "configured" : "omitted_after_401"/);
	assert.match(source, /authentication_mode: authenticationMode/);
	assert.match(source, /session\?\.user/);
	assert.match(source, /configuredAuthenticationMode !== "auto"/);
	assert.match(source, /if \(!headers\.has\("oai-session-id"\)\) headers\.set\("oai-session-id", nextAuth\.sessionID\)/);
	assert.doesNotMatch(source, /headers\["oai-session-id"\] = randomUUID\(\)/);
});

test("route failures are bound to the active operation without broad post-submit retries", () => {
	assert.match(source, /workerGenerationOperation\(worker\)\?\.routeFailure\.fail\(error\)/);
	assert.match(source, /operation\.routeFailure\.race\(/);
	assert.match(source, /operation\.submitted = true/);
	assert.match(source, /await resetWorkerPage\(worker\)/);
	assert.match(source, /error\.retrySafe === false/);
	assert.match(source, /retryTransientFrontendOnce\(/);
	assert.match(source, /TRANSIENT_FRONTEND_UNAVAILABLE_CODE/);
});

test("browser text completion reads only the assistant body", () => {
	assert.match(source, /import \{ readAssistantText \} from "\.\/assistant-text\.mjs"/);
	assert.match(source, /import \{ ConversationStreamDecoder, parseConversationStream \} from "\.\/conversation-stream\.mjs"/);
	assert.match(source, /import \{ composerMessageText \} from "\.\/composer-messages\.mjs"/);
	assert.match(source, /composerMessageText\(messages, apiFidelityPrompt\)/);
	assert.match(source, /async function completedAssistantText\(/);
	assert.match(source, /networkTextPromise,/);
	assert.match(source, /!operation\.networkResponseSeen && isTransientFrontendErrorText\(previous\)/);
	assert.match(source, /transientErrorSince >= frontendErrorGraceMs/);
	assert.match(source, /stopping === 0 && streamingMarkers === 0 && Date\.now\(\) - transientErrorSince/);
	assert.match(source, /fatalRenderError/);
	assert.match(source, /assistantProgressFailure/);
	assert.match(source, /GPTWEB_BROWSER_ASSISTANT_EMPTY_TIMEOUT_SECONDS/);
	assert.match(source, /GPTWEB_BROWSER_MAX_OUTPUT_CHARS/);
	assert.match(source, /enforceAssistantOutputLimit\(previous\)/);
	assert.match(source, /progressFailure\.message/);
	assert.match(source, /generationActivitySelector/);
	assert.match(source, /streamMarkerCount: streamingMarkers/);
	assert.match(source, /streamingMarkers === 0 && Date\.now\(\) - stableSince/);
	assert.match(source, /if \(completed\) await initializeWorkerReadiness\(worker\);\s*else void initializeWorkerReadiness\(worker\);/);
	assert.match(source, /upstream_frontend_unavailable[^\n]+503, frontendRetryAfterSeconds/);
	assert.match(source, /response\.setHeader\("Retry-After", String\(error\.retryAfter\)\)/);
	assert.match(source, /renderedAssistantText\(worker, p, assistants, before\)/);
	assert.match(source, /const text = await readAssistantText\(last\)\.catch/);
	assert.match(source, /isNewAssistantSnapshot\(snapshot, before\)/);
	assert.doesNotMatch(source, /const current = \(await last\.innerText\(\)\)\.trim\(\)/);
	assert.match(source, /Date\.now\(\) - stableSince >= 1200/);
	assert.match(source, /button\[data-testid="stop-button"\]/);
	assert.match(source, /return sendJSON\(response, 200, result\)/);
	assert.match(source, /new BufferedTextPublisher\(emitText, \{\s*holdback: streamHoldbackChars,\s*maxLength: maxAssistantOutputChars/);
	assert.match(source, /relay_streaming: \{ \.\.\.relayStreaming \}/);
	assert.match(source, /acceptsRelayStream\(request\.headers\.accept\)/);
	assert.match(source, /relayStream\.finish\(result\)/);
	assert.doesNotMatch(source, /MutationObserver/);
});

test("browser operations use an isolated bounded concurrent scheduler", () => {
	assert.match(source, /import \{ [^}]*RelayScheduler[^}]*RelaySchedulerError[^}]* \} from "\.\/relay-scheduler\.mjs"/);
	assert.match(source, /GPTWEB_BROWSER_CONCURRENCY/);
	assert.match(source, /maxConcurrency: browserConcurrency/);
	assert.match(source, /scheduler\.enqueue\(async \(\{ signal, slot \}\)/);
	assert.match(source, /const worker = browserWorkers\[slot\]/);
	assert.match(source, /key: schedulingKey/);
	assert.match(source, /queue_depth: scheduler\.queuedCount/);
	assert.match(source, /active_count: scheduler\.activeCount/);
	assert.match(source, /scheduler\.close\(\)/);
	assert.match(source, /route_ownership: \{ \.\.\.routeOwnership \}/);
	assert.match(source, /unownedAmbiguous/);
	assert.match(source, /observed_traffic: \{ \.\.\.observedTraffic \}/);
	assert.match(source, /const requestID = normalizeRequestID\(request\.headers\["x-request-id"\]\)/);
	assert.match(source, /request_id: worker\.requestID/);
	assert.match(source, /owner: requestID \|\| request\.url/);
	assert.match(source, /launched\.on\("request", observeBrowserRequest\)/);
	assert.doesNotMatch(source, /let activeModel\s*=/);
	assert.doesNotMatch(source, /let activeChat\s*=/);
	assert.doesNotMatch(source, /queue = queue\.then\(operation, operation\)/);
});

test("browser reliability control shrinks capacity before releasing failed work", () => {
	assert.match(source, /import \{ RELIABILITY_FAILURE_KINDS, ReliabilityController \} from "\.\/reliability-controller\.mjs"/);
	assert.match(source, /GPTWEB_BROWSER_STABLE_CONCURRENCY/);
	assert.match(source, /GPTWEB_BROWSER_DEGRADED_CONCURRENCY/);
	assert.match(source, /GPTWEB_BROWSER_TARGET_FAILURE_PPM/);
	assert.match(source, /scheduler\.setCapacity\(reliabilityController\.capacity\)/);
	assert.match(source, /await waitForReliabilityPacing\(signal\)/);
	assert.match(source, /recordReliabilityFailure\(signal\.aborted/);
	assert.match(source, /recordReliabilitySuccess\(\)/);
	assert.match(source, /reliabilityController\.throttle\(performance\.now\(\)\)/);
	assert.match(source, /reliabilityController\.recordAdaptiveFailure\(/);
	assert.match(source, /reliabilityController\.snapshot\(performance\.now\(\)\)/);
	assert.match(source, /\breliability,\s*\n/);
	assert.match(source, /automatic_frontend_retry: automaticFrontendRetrySnapshot\(\)/);
	assert.match(source, /readDurableJSONState\(reliabilityStatePath\)/);
	assert.match(source, /reliabilityController\.exportState\(\)/);
	assert.match(source, /reliability_persistence: \{/);
	assert.match(source, /await reliabilityStateStore\.flush\(\)/);
	assert.doesNotMatch(source, /recordReliabilityFailure[^]*runChat\(worker, input\)[^]*runChat\(worker, input\)/);
});

test("browser workers scale pages down to an idle warm floor", () => {
	assert.match(source, /GPTWEB_BROWSER_MIN_WARM_WORKERS/);
	assert.match(source, /GPTWEB_BROWSER_IDLE_PAGE_SECONDS/);
	assert.match(source, /shouldRetireIdlePage/);
	assert.match(source, /shouldCollectIdleWarmPage/);
	assert.match(source, /retireIdleWorkerPages/);
	assert.match(source, /resident_pages: residentPages/);
	assert.match(source, /idle_page_retirements: idlePageRetirements/);
	assert.match(source, /idle_garbage_collections: idleGarbageCollections/);
	assert.match(source, /currentPage\.requestGC\(\)/);
	assert.match(source, /void warmMinimumWorkers\(\)/);
	assert.doesNotMatch(source, /void warmRemainingWorkers\(\)/);
});

test("browser requests avoid redundant fresh-page delays", () => {
	assert.match(source, /import \{ fillRichComposer \} from "\.\/composer-input\.mjs"/);
	assert.match(source, /await fillRichComposer\(p, prompt, text\)/);
	assert.match(source, /composer_input_modes: \{ \.\.\.composerInputModes \}/);
	assert.match(source, /canReuseConversationPage/);
	assert.match(source, /await prepareConversationPage\(p, conversationID\)/);
	assert.match(source, /if \(!requireHistory\) return assistants\.count\(\)/);
	assert.match(source, /GPTWEB_BROWSER_CONVERSATION_ID_GRACE_MS/);
	assert.doesNotMatch(source, /setTimeout\(\(\) => resolve\(null\), 1500\)/);
});

test("relay health is an authenticated cached snapshot, not a live browser probe", () => {
	const start = source.indexOf('if (request.method === "GET" && request.url === "/healthz")');
	const end = source.indexOf('if (request.method === "GET" && request.url === "/models")', start);
	assert.notEqual(start, -1);
	assert.notEqual(end, -1);
	const healthRoute = source.slice(start, end);
	assert.match(healthRoute, /request\.headers\.authorization !== `Bearer \$\{apiKey\}`/);
	assert.match(healthRoute, /frontend_ready: frontendReady/);
	assert.match(healthRoute, /active_operations: activeOperations/);
	assert.match(healthRoute, /ready_workers: readyWorkers/);
	assert.match(healthRoute, /queue_depth: scheduler\.queuedCount/);
	assert.match(healthRoute, /heap_used_bytes: memory\.heapUsed/);
	assert.doesNotMatch(healthRoute, /await |authenticationStatus\(|page\.evaluate\(|pageDiagnostics\(/);
});

test("live structural diagnostics are isolated from health and require relay authentication", () => {
	const start = source.indexOf('if (request.method === "GET" && request.url === "/diagnostics")');
	const end = source.indexOf('if (request.method !== "POST"', start);
	assert.notEqual(start, -1);
	assert.notEqual(end, -1);
	const route = source.slice(start, end);
	assert.match(route, /request\.headers\.authorization !== `Bearer \$\{apiKey\}`/);
	assert.match(route, /await pageDiagnostics\(worker\)/);
	assert.match(route, /await serviceWorkerDiagnostics\(\)/);
	assert.match(route, /await browserTargetDiagnostics\(\)/);
});

test("stale sessions self-heal and only classified frontend 503 failures replay once", () => {
	assert.match(source, /GPTWEB_BROWSER_READINESS_RETRY_SECONDS/);
	assert.match(source, /recoverRelayReadiness\(\)/);
	assert.match(source, /readinessRecoveryTimer = setInterval/);
	assert.match(source, /async function resetBrowserContext\(\)/);
	assert.match(source, /async function resetWorkerPage\(worker\)/);
	assert.match(source, /async function runWithBrowserRecovery\(worker, operation, signal\)/);
	assert.match(source, /throwIfOperationAborted\(signal\)/);
	assert.match(source, /worker\.warmGeneration\+\+/);
	assert.match(source, /request\.once\("aborted", interrupt\)/);
	assert.match(source, /response\.once\("close", interrupt\)/);
	assert.match(source, /await recycleBrowserIfNeeded\(worker, operationCompleted\)/);
	assert.match(source, /browser_recycles: browserRecycles/);
	assert.match(source, /if \(error instanceof Error && error\.retrySafe === false\) return false/);
	assert.match(source, /retryTransientFrontendOnce\([\s\S]*onRetryAttempt:[\s\S]*onRetryFailure:/);
});

test("relay bounds slow clients and long-lived keep-alive sockets", () => {
	assert.match(source, /server\.requestTimeout = 60_000/);
	assert.match(source, /server\.headersTimeout = 15_000/);
	assert.match(source, /server\.keepAliveTimeout = 5_000/);
	assert.match(source, /server\.maxHeadersCount = 64/);
	assert.match(source, /server\.maxRequestsPerSocket = 100/);
});

test("relay supervision starts the server behind a promise-only handler guard", () => {
	assert.match(supervisor, /guarded-server\.mjs/);
	assert.match(supervisor, /spawn\(process\.execPath, \[serverPath\]/);
	assert.match(supervisor, /child\.once\("close"/);
	assert.match(supervisor, /restartTimer = setTimeout\(launch, delay\)/);
	assert.match(supervisor, /GPTWEB_BROWSER_RELAY_PID_FILE/);
	assert.match(guardedEntry, /import "\.\/handler-guard\.mjs"/);
	assert.match(guardedEntry, /import\("\.\/server\.mjs"\)/);
	assert.doesNotMatch(guardedEntry, /playwright-guard/);
	assert.doesNotMatch(guardedEntry, /install(?:AssistantNetworkRescue|ComposerRescue|PrepareGateProbe|ProtocolEndpointProbe|ProtocolFlightRecorder)RequireHook/);
	assert.match(handlerGuard, /Promise\.resolve\(result\)\.catch/);
	assert.match(handlerGuard, /response\.destroyed \|\| response\.writableEnded/);
	assert.doesNotMatch(handlerGuard, /response\.writeHead\s*=/);
	assert.doesNotMatch(handlerGuard, /response\.write\s*=/);
	assert.doesNotMatch(handlerGuard, /response\.end\s*=/);
	assert.equal(packageDocument.scripts.start, "node supervisor.mjs");
});

test("relay supervisor replaces an exited child process", async () => {
	const fixture = fs.mkdtempSync(path.join(os.tmpdir(), "gptweb2api-relay-supervisor-"));
	const fixtureSupervisor = path.join(fixture, "supervisor.mjs");
	const statePath = path.join(fixture, "launches.txt");
	const childPIDPath = path.join(fixture, "relay.pid");
	fs.copyFileSync(new URL("./supervisor.mjs", import.meta.url), fixtureSupervisor);
	fs.writeFileSync(path.join(fixture, "guarded-server.mjs"), `
import fs from "node:fs";
const statePath = process.env.GPTWEB_SUPERVISOR_TEST_STATE;
const launches = Number(fs.existsSync(statePath) ? fs.readFileSync(statePath, "utf8") : "0") + 1;
fs.writeFileSync(statePath, String(launches));
if (launches === 1) process.exit(23);
setInterval(() => {}, 1000);
`, "utf8");

	const processUnderTest = spawn(process.execPath, [fixtureSupervisor], {
		env: {
			...process.env,
			GPTWEB_BROWSER_RELAY_PID_FILE: childPIDPath,
			GPTWEB_SUPERVISOR_TEST_STATE: statePath,
		},
		stdio: "ignore",
	});
	try {
		const deadline = Date.now() + 5_000;
		while (Date.now() < deadline) {
			if (fs.existsSync(statePath) && Number(fs.readFileSync(statePath, "utf8")) >= 2 && fs.existsSync(childPIDPath)) break;
			await new Promise((resolve) => setTimeout(resolve, 25));
		}
		const launches = fs.existsSync(statePath) ? Number(fs.readFileSync(statePath, "utf8")) : 0;
		assert.equal(launches, 2);
		assert.match(fs.readFileSync(childPIDPath, "utf8"), /^\d+$/);
	} finally {
		if (processUnderTest.exitCode === null && processUnderTest.signalCode === null) {
			const closed = new Promise((resolve) => processUnderTest.once("close", resolve));
			processUnderTest.kill("SIGTERM");
			await closed;
		}
		fs.rmSync(fixture, { recursive: true, force: true });
	}
});
