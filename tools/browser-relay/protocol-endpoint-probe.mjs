import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const Module = require("node:module");
const DEFAULT_OUTPUT = path.join(os.tmpdir(), "gptweb2api-local", "browser-endpoint-diagnostic.json");
let hookInstalled = false;
let originalLoad = null;
const moduleWrappers = new WeakMap();
const browserTypeWrappers = new WeakMap();
const attachedContexts = new WeakSet();

function blankNamespaces() { return { api: 0, anon: 0, root: 0, other: 0 }; }
function namespaceFor(pathname) {
  if (pathname.startsWith("/backend-api/")) return "api";
  if (pathname.startsWith("/backend-anon/")) return "anon";
  if (pathname.startsWith("/")) return "root";
  return "other";
}

export function classifyProtocolEndpoint(rawURL, method = "GET") {
  try {
    const url = new URL(rawURL);
    if (url.hostname !== "chatgpt.com") return null;
    const pathname = url.pathname;
    const verb = String(method || "GET").toUpperCase();
    const namespace = namespaceFor(pathname);
    if (verb === "POST" && pathname.endsWith("/f/conversation/prepare")) return { kind: "conversation_prepare", variant: "f", namespace };
    if (verb === "POST" && pathname.endsWith("/conversation/prepare")) return { kind: "conversation_prepare", variant: "singular", namespace };
    if (verb === "POST" && pathname.endsWith("/f/conversation")) return { kind: "conversation", variant: "f", namespace };
    if (verb === "POST" && pathname.endsWith("/conversation") && !pathname.endsWith("/f/conversation")) return { kind: "conversation", variant: "singular", namespace };
    if (verb === "POST" && pathname.endsWith("/sentinel/chat-requirements/prepare")) return { kind: "sentinel_prepare", variant: null, namespace };
    if (verb === "POST" && pathname.endsWith("/sentinel/chat-requirements/finalize")) return { kind: "sentinel_finalize", variant: null, namespace };
    if (verb === "POST" && pathname.endsWith("/sentinel/chat-requirements")) return { kind: "sentinel_requirements", variant: null, namespace };
    if (verb === "POST" && pathname.endsWith("/sentinel/ping")) return { kind: "sentinel_ping", variant: null, namespace };
    if (verb === "GET" && pathname.endsWith("/celsius/ws/user")) return { kind: "celsius_ws_user", variant: null, namespace };
    return null;
  } catch { return null; }
}

function makeSnapshot(outputFile) {
  return {
    schema: "titan_chatgpt_endpoint_probe_v1",
    updated_at: new Date().toISOString(),
    output_file_class: path.basename(outputFile),
    behavior_mutation: false,
    privacy: { raw_urls: false, raw_headers: false, credentials: false, request_bodies: false, identifiers: false },
    main_conversation_posts_total: 0,
    last_main_conversation_variant: null,
    last_main_conversation_namespace: null,
    conversation: { f: blankNamespaces(), singular: blankNamespaces() },
    conversation_prepare: { f: blankNamespaces(), singular: blankNamespaces() },
    sentinel_prepare: blankNamespaces(), sentinel_finalize: blankNamespaces(), sentinel_requirements: blankNamespaces(), sentinel_ping: blankNamespaces(), celsius_ws_user: blankNamespaces(),
  };
}

export class EndpointProtocolRecorder {
  constructor(outputFile = process.env.GPTWEB_BROWSER_ENDPOINT_DIAGNOSTIC || DEFAULT_OUTPUT) {
    this.outputFile = path.resolve(outputFile);
    this.snapshot = makeSnapshot(this.outputFile);
    this.persistTimer = null;
    this.flush();
  }
  noteRequest(request) {
    let result;
    try { result = classifyProtocolEndpoint(request.url(), request.method()); } catch { return; }
    if (!result) return;
    const { kind, variant, namespace } = result;
    if (kind === "conversation" || kind === "conversation_prepare") {
      this.snapshot[kind][variant][namespace] += 1;
      if (kind === "conversation") {
        this.snapshot.main_conversation_posts_total += 1;
        this.snapshot.last_main_conversation_variant = variant;
        this.snapshot.last_main_conversation_namespace = namespace;
      }
    } else this.snapshot[kind][namespace] += 1;
    this.flush();
  }
  attach(context) {
    if (!context || attachedContexts.has(context)) return context;
    attachedContexts.add(context);
    context.on("request", (request) => this.noteRequest(request));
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
  const proxy = new Proxy(browserType, { get(target, property) {
    if (property === "launchPersistentContext") return async (...args) => {
      const context = await target.launchPersistentContext(...args);
      recorder.attach(context);
      return context;
    };
    const value = Reflect.get(target, property, target);
    return typeof value === "function" ? value.bind(target) : value;
  }});
  browserTypeWrappers.set(browserType, proxy);
  return proxy;
}
function wrapPlaywrightModule(playwright, recorder) {
  if (!playwright || moduleWrappers.has(playwright)) return moduleWrappers.get(playwright) || playwright;
  const proxy = new Proxy(playwright, { get(target, property) {
    if (property === "chromium") return wrapBrowserType(target.chromium, recorder);
    return Reflect.get(target, property, target);
  }});
  moduleWrappers.set(playwright, proxy);
  return proxy;
}
export function installProtocolEndpointProbeRequireHook(options = {}) {
  if (hookInstalled) return () => {};
  const recorder = new EndpointProtocolRecorder(options.outputFile);
  hookInstalled = true;
  originalLoad = Module._load;
  Module._load = function protocolEndpointProbeLoad(request, parent, isMain) {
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
