import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const serverPath = path.join(here, "guarded-server.mjs");
const childPIDPath = String(process.env.GPTWEB_BROWSER_RELAY_PID_FILE || "").trim();

function durationEnvironment(name, fallbackSeconds, minimumSeconds, maximumSeconds) {
	const raw = String(process.env[name] ?? "").trim();
	const seconds = raw === "" ? fallbackSeconds : Number(raw);
	if (!Number.isSafeInteger(seconds) || seconds < minimumSeconds || seconds > maximumSeconds) {
		throw new Error(`${name} must be an integer between ${minimumSeconds} and ${maximumSeconds}`);
	}
	return seconds * 1_000;
}

const relayBaseURL = String(process.env.GPTWEB_BROWSER_RELAY_URL || `http://127.0.0.1:${process.env.GPTWEB_BROWSER_RELAY_PORT || "8790"}`).replace(/\/$/, "");
const relayKey = String(process.env.GPTWEB_BROWSER_RELAY_KEY || "");
const healthIntervalMS = durationEnvironment("GPTWEB_BROWSER_HEALTH_INTERVAL_SECONDS", 15, 5, 300);
const unreadyRestartMS = durationEnvironment("GPTWEB_BROWSER_UNREADY_RESTART_SECONDS", 180, 60, 3_600);
const operationHangMS = durationEnvironment("GPTWEB_BROWSER_OPERATION_HANG_SECONDS", 360, 240, 3_600);

let child;
let restartTimer;
let healthTimer;
let stopping = false;
let rapidFailures = 0;
let healthFailures = 0;
let unreadySince = 0;
let checkingHealth = false;
let restartingChild = false;

function log(message) {
	process.stderr.write(`[relay-supervisor ${new Date().toISOString()}] ${message}\n`);
}

function writeChildPID(pid) {
	if (!childPIDPath) return;
	fs.mkdirSync(path.dirname(childPIDPath), { recursive: true });
	fs.writeFileSync(childPIDPath, String(pid), "utf8");
}

function removeChildPID(pid) {
	if (!childPIDPath) return;
	try {
		if (fs.readFileSync(childPIDPath, "utf8").trim() === String(pid)) fs.unlinkSync(childPIDPath);
	} catch {
		// A missing or replaced PID file needs no cleanup.
	}
}

function launch() {
	if (stopping) return;
	const startedAt = Date.now();
	child = spawn(process.execPath, [serverPath], {
		cwd: here,
		env: process.env,
		stdio: "inherit",
		windowsHide: true,
	});
	if (Number.isInteger(child.pid)) writeChildPID(child.pid);
	log(`started relay pid=${child.pid}`);

	child.once("error", (error) => log(`relay process error: ${error.message}`));
	child.once("close", (code, signal) => {
		const exitedPID = child?.pid;
		removeChildPID(exitedPID);
		child = undefined;
		restartingChild = false;
		healthFailures = 0;
		unreadySince = 0;
		if (stopping) {
			process.exit(0);
			return;
		}
		const lifetime = Date.now() - startedAt;
		rapidFailures = lifetime >= 60_000 ? 0 : rapidFailures + 1;
		const delay = Math.min(30_000, 1_000 * (2 ** Math.min(rapidFailures - 1, 5)));
		log(`relay exited code=${code ?? "none"} signal=${signal ?? "none"} lifetime_ms=${lifetime}; restarting_in_ms=${delay}`);
		restartTimer = setTimeout(launch, delay);
	});
}

function restartUnhealthyChild(reason) {
	if (stopping || restartingChild || !child) return;
	restartingChild = true;
	const target = child;
	log(`restarting unhealthy relay: ${reason}`);
	target.kill("SIGTERM");
	setTimeout(() => {
		if (child === target && child.exitCode === null && child.signalCode === null) target.kill("SIGKILL");
	}, 5_000).unref();
}

async function checkHealth() {
	if (stopping || checkingHealth || !child || restartingChild) return;
	checkingHealth = true;
	try {
		const headers = relayKey ? { Authorization: `Bearer ${relayKey}` } : undefined;
		const response = await fetch(`${relayBaseURL}/healthz`, { headers, signal: AbortSignal.timeout(5_000) });
		if (!response.ok) throw new Error(`HTTP ${response.status}`);
		const health = await response.json();
		healthFailures = 0;
		const operationAges = Array.isArray(health?.active_operations)
			? health.active_operations.map((operation) => Number(operation?.age_ms || 0))
			: [];
		operationAges.push(Number(health?.active_operation?.age_ms || 0));
		const operationAge = Math.max(0, ...operationAges.filter(Number.isFinite));
		if (operationAge >= operationHangMS) {
			restartUnhealthyChild(`active operation exceeded ${operationHangMS} ms`);
			return;
		}
		if (health?.ok) {
			unreadySince = 0;
			return;
		}
		unreadySince ||= Date.now();
		if (Date.now() - unreadySince >= unreadyRestartMS) restartUnhealthyChild(`readiness remained false for ${unreadyRestartMS} ms`);
	} catch (error) {
		healthFailures++;
		if (healthFailures >= 3) restartUnhealthyChild(`health probe failed ${healthFailures} times (${error instanceof Error ? error.message : "unknown error"})`);
	} finally {
		checkingHealth = false;
	}
}

function shutdown(signal) {
	if (stopping) return;
	stopping = true;
	if (restartTimer) clearTimeout(restartTimer);
	if (healthTimer) clearInterval(healthTimer);
	if (!child) {
		process.exit(0);
		return;
	}
	const pid = child.pid;
	if (Number.isInteger(pid)) child.kill(signal);
	else process.exit(0);
	setTimeout(() => {
		if (child && child.pid === pid) child.kill("SIGKILL");
	}, 15_000).unref();
}

for (const signal of ["SIGINT", "SIGTERM"]) {
	process.on(signal, () => shutdown(signal));
}

launch();
healthTimer = setInterval(() => { void checkHealth(); }, healthIntervalMS);
healthTimer.unref();
