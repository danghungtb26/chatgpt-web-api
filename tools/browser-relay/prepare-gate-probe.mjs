import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const Module = require("node:module");
const DEFAULT_OUTPUT = path.join(os.tmpdir(), "gptweb2api-local", "browser-prepare-gate-diagnostic.json");

let hookInstalled = false;
let originalLoad = null;
const moduleWrappers = new WeakMap();
const browserTypeWrappers = new WeakMap();
const attachedContexts = new WeakSet();

function namespaceFor(pathname) {
  if (pathname.startsWith("/backend-api/")) return "api";
  if (pathname.startsWith("/backend-anon/")) return "anon";
  if (pathname.startsWith("/")) return "root";
  return "other";
}

function prepareVariant(pathname) {
  if (pathname.endsWith("/f/conversation/prepare")) return "f";
  if (pathname.endsWith("/conversation/prepare")) return "singular";
  return null;
}

function targetClass(value) {
  const pathname = String(value || "").split("?", 1)[0];
  if (!pathname) return "absent";
  if (pathname === "/backend-api/f/conversation/prepare") return "backend_api_f_prepare";
  if (pathname === "/backend-anon/f/conversation/prepare") return "backend_anon_f_prepare";
  if (pathname === "/backend-api/conversation/prepare") return "backend_api_singular_prepare";
  if (pathname === "/backend-anon/conversation/prepare") return "backend_anon_singular_prepare";
  if (pathname === "/conversation/prepare") return "root_singular_prepare";
  return "other";
}

function failureClass(value) {
  const text = String(value || "").toLowerCase();
  if (!text) return "unknown";
  if (text.includes("timeout") || text.includes("timed")) return "timeout";
  if (text.includes("aborted")) return "aborted";
  if (text.includes("refused")) return "connection_refused";
  if (text.includes("reset")) return "connection_reset";
  if (text.includes("closed")) return "closed";
  if (text.includes("dns") || text.includes("name_not_resolved")) return "dns";
  if (text.includes("certificate") || text.includes("ssl") || text.includes("tls")) return "tls";
  return "other";
}

function contentTypeClass(headers) {
  const value = String(headers?.["content-type"] || headers?.["Content-Type"] || "").toLowerCase();
  if (value.includes("application/json")) return "json";
  if (value.includes("text/event-stream")) return "event_stream";
  if (value.includes("text/html")) return "html";
  return value ? "other" : "unknown";
}

export function classifyPrepareRequest(rawURL, method = "GET", headers = {}) {
  try {
    const url = new URL(rawURL);
    if (url.hostname !== "chatgpt.com" || String(method || "GET").toUpperCase() !== "POST") return null;
    const variant = prepareVariant(url.pathname);
    if (!variant) return null;
    const normalized = Object.fromEntries(Object.entries(headers || {}).map(([key, value]) => [String(key).toLowerCase(), value]));
    const conduit = String(normalized["x-conduit-token"] || "");
    return {
      namespace: namespaceFor(url.pathname),
      variant,
      target_path_class: targetClass(normalized["x-openai-target-path"]),
      target_route_class: targetClass(normalized["x-openai-target-route"]),
      authorization_present: Boolean(String(normalized.authorization || "").trim()),
      session_present: Boolean(String(normalized["oai-session-id"] || "").trim()),
      device_present: Boolean(String(normalized["oai-device-id"] || "").trim()),
      turn_trace_present: Boolean(String(normalized["x-oai-turn-trace-id"] || "").trim()),
      conduit_header_class: conduit === "no-token" ? "no_token" : conduit ? "present" : "absent",
    };
  } catch {
    return null;
  }
}

function makeEvent() {
  return {
    namespace: null,
    variant: null,
    target_path_class: null,
    target_route_class: null,
    authorization_present: false,
    session_present: false,
    device_present: false,
    turn_trace_present: false,
    conduit_header_class: "absent",
    response_status: null,
    response_content_type: "unknown",
    response_challenge: false,
    body_scanned: false,
    conduit_token_present: false,
    status_ok_present: false,
    error_key_present: false,
    request_failed: false,
    failure_class: null,
  };
}

function makeSnapshot(outputFile) {
  return {
    schema: "titan_chatgpt_prepare_gate_probe_v1",
    updated_at: new Date().toISOString(),
    output_file_class: path.basename(outputFile),
    behavior_mutation: false,
    privacy: {
      raw_urls: false,
      raw_headers: false,
      credentials: false,
      request_bodies: false,
      response_bodies: false,
      identifiers: false,
    },
    prepare_requests_total: 0,
    prepare_events: [],
  };
}

export class PrepareGateRecorder {
  constructor(outputFile = process.env.GPTWEB_BROWSER_PREPARE_GATE_DIAGNOSTIC || DEFAULT_OUTPUT) {
    this.outputFile = path.resolve(outputFile);
    this.snapshot = makeSnapshot(this.outputFile);
    this.requestEvents = new WeakMap();
    this.flush();
  }

  async noteRequest(request) {
    let headers = {};
    try { headers = await request.allHeaders(); } catch { /* structural defaults only */ }
    const classified = classifyPrepareRequest(request.url(), request.method(), headers);
    if (!classified) return;
    const event = { ...makeEvent(), ...classified };
    this.snapshot.prepare_requests_total += 1;
    if (this.snapshot.prepare_events.length < 8) {
      this.snapshot.prepare_events.push(event);
      this.requestEvents.set(request, event);
    }
    this.flush();
  }

  async noteResponse(response) {
    const request = response.request();
    const event = this.requestEvents.get(request);
    if (!event) return;
    event.response_status = response.status();
    try {
      const headers = await response.allHeaders();
      event.response_content_type = contentTypeClass(headers);
      event.response_challenge = String(headers["cf-mitigated"] || "").toLowerCase() === "challenge";
    } catch { /* keep structural defaults */ }
    this.flush();
  }

  async noteFinished(request) {
    const event = this.requestEvents.get(request);
    if (!event) return;
    try {
      const response = await request.response();
      if (!response) return;
      const body = await response.body();
      const text = body.toString("utf8");
      event.body_scanned = true;
      event.conduit_token_present = /"conduit_token"\s*:/.test(text);
      event.status_ok_present = /"status"\s*:\s*"ok"/.test(text);
      event.error_key_present = /"(?:error|detail|message)"\s*:/.test(text);
    } catch { /* body exposure is optional */ }
    this.flush();
  }

  noteFailed(request) {
    const event = this.requestEvents.get(request);
    if (!event) return;
    event.request_failed = true;
    try { event.failure_class = failureClass(request.failure()?.errorText); } catch { event.failure_class = "unknown"; }
    this.flush();
  }

  attach(context) {
    if (!context || attachedContexts.has(context)) return context;
    attachedContexts.add(context);
    context.on("request", (request) => { void this.noteRequest(request); });
    context.on("response", (response) => { void this.noteResponse(response); });
    context.on("requestfinished", (request) => { void this.noteFinished(request); });
    context.on("requestfailed", (request) => this.noteFailed(request));
    return context;
  }

  flush() {
    this.snapshot.updated_at = new Date().toISOString();
    try {
      fs.mkdirSync(path.dirname(this.outputFile), { recursive: true });
      const temporary = `${this.outputFile}.tmp`;
      fs.writeFileSync(temporary, JSON.stringify(this.snapshot, null, 2), { encoding: "utf8", mode: 0o600 });
      fs.renameSync(temporary, this.outputFile);
    } catch { /* diagnostics never affect relay behavior */ }
  }
}

function wrapBrowserType(browserType, recorder) {
  if (!browserType || browserTypeWrappers.has(browserType)) return browserTypeWrappers.get(browserType) || browserType;
  const proxy = new Proxy(browserType, {
    get(target, property) {
      if (property === "launchPersistentContext") return async (...args) => {
        const context = await target.launchPersistentContext(...args);
        recorder.attach(context);
        return context;
      };
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  browserTypeWrappers.set(browserType, proxy);
  return proxy;
}

function wrapPlaywrightModule(playwright, recorder) {
  if (!playwright || moduleWrappers.has(playwright)) return moduleWrappers.get(playwright) || playwright;
  const proxy = new Proxy(playwright, {
    get(target, property) {
      if (property === "chromium") return wrapBrowserType(target.chromium, recorder);
      return Reflect.get(target, property, target);
    },
  });
  moduleWrappers.set(playwright, proxy);
  return proxy;
}

export function installPrepareGateProbeRequireHook(options = {}) {
  if (hookInstalled) return () => {};
  const recorder = new PrepareGateRecorder(options.outputFile);
  hookInstalled = true;
  originalLoad = Module._load;
  Module._load = function prepareGateProbeLoad(request, parent, isMain) {
    const loaded = originalLoad.call(this, request, parent, isMain);
    if (request === "playwright-core" || request === "playwright") return wrapPlaywrightModule(loaded, recorder);
    return loaded;
  };
  return () => {
    recorder.flush();
    if (!hookInstalled) return;
    Module._load = originalLoad;
    originalLoad = null;
    hookInstalled = false;
  };
}
