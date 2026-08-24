import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const Module = require("node:module");

const LEGACY_PROMPT_SELECTOR = "#prompt-textarea";
const LEGACY_SEND_SELECTOR = 'button[data-testid="send-button"]';
const BASE_WS_TOPICS = new Set(["calpico-chatgpt", "conversations", "app_notifications"]);
const DEFAULT_OUTPUT = path.join(os.tmpdir(), "gptweb2api-local", "browser-protocol-diagnostic.json");

const moduleWrappers = new WeakMap();
const browserTypeWrappers = new WeakMap();
const contextWrappers = new WeakMap();
const pageWrappers = new WeakMap();
let hookInstalled = false;
let originalLoad = null;

function nowISO() {
  return new Date().toISOString();
}

function elapsedMs(startedAt) {
  return startedAt ? Math.max(0, Date.now() - startedAt) : null;
}

export function classifyChatGPTURL(rawURL, method = "GET") {
  try {
    const url = new URL(rawURL);
    if (url.hostname !== "chatgpt.com") return null;
    const pathname = url.pathname;
    const namespace = pathname.startsWith("/backend-anon/") ? "anon"
      : pathname.startsWith("/backend-api/") ? "api" : "other";
    const normalizedMethod = String(method || "GET").toUpperCase();
    let kind = null;
    if (normalizedMethod === "POST" && pathname.endsWith("/f/conversation")) kind = "conversation";
    else if (normalizedMethod === "POST" && pathname.endsWith("/f/conversation/prepare")) kind = "conversation_prepare";
    else if (normalizedMethod === "POST" && pathname.endsWith("/sentinel/chat-requirements/prepare")) kind = "sentinel_prepare";
    else if (normalizedMethod === "POST" && pathname.endsWith("/sentinel/chat-requirements/finalize")) kind = "sentinel_finalize";
    else if (normalizedMethod === "POST" && pathname.endsWith("/sentinel/chat-requirements")) kind = "sentinel_requirements";
    else if (normalizedMethod === "POST" && pathname.endsWith("/sentinel/ping")) kind = "sentinel_ping";
    else if (normalizedMethod === "GET" && pathname.endsWith("/celsius/ws/user")) kind = "celsius_ws_user";
    else if (normalizedMethod === "POST" && pathname.endsWith("/conversation/init")) kind = "conversation_init";
    else if (normalizedMethod === "GET" && /\/conversation\/[^/]+\/stream_status$/.test(pathname)) kind = "stream_status";
    return kind ? { kind, namespace } : null;
  } catch {
    return null;
  }
}

function safeFailureClass(value) {
  const text = String(value || "").toLowerCase();
  if (!text) return "unknown";
  if (text.includes("timed") || text.includes("timeout")) return "timeout";
  if (text.includes("aborted")) return "aborted";
  if (text.includes("refused")) return "connection_refused";
  if (text.includes("reset")) return "connection_reset";
  if (text.includes("closed")) return "closed";
  if (text.includes("dns") || text.includes("name_not_resolved")) return "dns";
  if (text.includes("certificate") || text.includes("ssl") || text.includes("tls")) return "tls";
  return "other";
}

function contentTypeClass(headers) {
  const raw = String(headers?.["content-type"] || headers?.["Content-Type"] || "").toLowerCase();
  if (raw.includes("text/event-stream")) return "event_stream";
  if (raw.includes("application/json")) return "json";
  if (raw.includes("text/html")) return "html";
  return raw ? "other" : "unknown";
}

export function scanConversationBody(buffer) {
  const text = Buffer.isBuffer(buffer) ? buffer.toString("utf8") : String(buffer || "");
  return {
    delta_encoding: /(?:"type"\s*:\s*"delta_encoding"|event:\s*delta_encoding)/.test(text),
    resume_conversation_token: /"type"\s*:\s*"resume_conversation_token"/.test(text),
    stream_handoff: /"type"\s*:\s*"stream_handoff"/.test(text),
    server_ste_metadata: /(?:"type"\s*:\s*"server_ste_metadata"|event:\s*server_ste_metadata)/.test(text),
    conversation_id_present: /"conversation_id"\s*:/.test(text),
    turn_topic_present: /(?:"turn_topic_id"\s*:|"topic_id"\s*:\s*"conversation-turn-)/.test(text),
    assistant_payload_seen: /"role"\s*:\s*"assistant"/.test(text),
    content_delta_seen: /\/message\/content\/(?:parts\/0|text)/.test(text) && /"o"\s*:\s*"(?:append|replace|add|patch)"/.test(text),
    done: /data:\s*\[DONE\]/.test(text) || /"type"\s*:\s*"done"/.test(text),
  };
}

function mergeFlags(target, source) {
  for (const [key, value] of Object.entries(source || {})) {
    if (typeof value === "boolean") target[key] ||= value;
  }
}

function walkObjects(value, visitor, depth = 0) {
  if (depth > 12 || value == null) return;
  if (Array.isArray(value)) {
    for (const item of value.slice(0, 200)) walkObjects(item, visitor, depth + 1);
    return;
  }
  if (typeof value !== "object") return;
  visitor(value);
  for (const child of Object.values(value)) walkObjects(child, visitor, depth + 1);
}

export function scanWebSocketPayload(payload) {
  const raw = Buffer.isBuffer(payload) ? payload.toString("utf8") : String(payload || "");
  const result = {
    connect_command_seen: false,
    base_subscriptions: [],
    turn_subscription_seen: false,
    encoded_item_count: 0,
    done_seen: false,
  };
  let parsed = null;
  try { parsed = JSON.parse(raw); } catch { /* raw scanning below */ }
  const base = new Set();
  if (parsed != null) {
    walkObjects(parsed, (obj) => {
      if (obj.command && typeof obj.command === "object") {
        if (obj.command.type === "connect") result.connect_command_seen = true;
        if (obj.command.type === "subscribe" && typeof obj.command.topic_id === "string") {
          if (BASE_WS_TOPICS.has(obj.command.topic_id)) base.add(obj.command.topic_id);
          if (obj.command.topic_id.startsWith("conversation-turn-")) result.turn_subscription_seen = true;
        }
      }
      if (typeof obj.encoded_item === "string") {
        result.encoded_item_count += 1;
        if (/data:\s*\[DONE\]/.test(obj.encoded_item) || /"type"\s*:\s*"done"/.test(obj.encoded_item)) result.done_seen = true;
      }
      if (obj.type === "done") result.done_seen = true;
    });
  }
  if (/conversation-turn-/.test(raw) && /"type"\s*:\s*"subscribe"/.test(raw)) result.turn_subscription_seen = true;
  if (/data:\s*\[DONE\]/.test(raw)) result.done_seen = true;
  result.base_subscriptions = [...base].sort();
  return result;
}

function blankStage() {
  return { seen: 0, last_status: null, failed: 0, last_failure_class: null, last_namespace: null };
}

function blankTurn() {
  return {
    started_at: null,
    fill_started: false,
    fill_completed: false,
    click_started: false,
    click_at: null,
    click_completed: false,
    click_error: false,
    click_to_conversation_request_ms: null,
    celsius_seen_before_click: false,
    websocket_seen_before_click: false,
    dom: {
      page_kind: "unknown",
      assistant_count_at_click: null,
      assistant_count_max: 0,
      assistant_grew_after_click: false,
      stop_button_seen: false,
      prompt_empty_after_click: null,
      login_link_seen: false,
    },
    http: {
      conversation_prepare: blankStage(),
      sentinel_prepare: blankStage(),
      sentinel_finalize: blankStage(),
      sentinel_requirements: blankStage(),
      sentinel_ping: blankStage(),
      celsius_ws_user: { ...blankStage(), websocket_url_present: false },
      conversation: {
        ...blankStage(),
        response_headers_seen: false,
        request_finished: false,
        content_type: "unknown",
        body_scanned: false,
        sse: scanConversationBody(""),
      },
      stream_status: blankStage(),
    },
    identity: {
      original_session_present: false,
      original_session_consistent: null,
      original_device_present: false,
      original_device_consistent: null,
      turn_trace_present: false,
      turn_trace_consistent: null,
    },
    ws: {
      chatgpt_socket_opened_after_turn_start: false,
      frames_sent: 0,
      frames_received: 0,
      connect_command_seen: false,
      base_subscriptions: [],
      turn_subscription_seen: false,
      encoded_item_received: 0,
      done_seen: false,
      socket_error_class: null,
      closed: 0,
    },
  };
}

export function classifyProtocolSnapshot(snapshot) {
  const turn = snapshot?.turn;
  if (!turn?.fill_started) return "AWAITING_TURN";
  if (!turn.click_started) return "TYPING_OR_PREPARING";
  const age = elapsedMs(turn.click_at);
  const conv = turn.http.conversation;
  if (turn.click_completed && conv.seen === 0 && age != null && age >= 22_000) return "CLICK_COMPLETED_WITHOUT_CONVERSATION_POST";
  if (conv.last_status != null && conv.last_status >= 400) return "CONVERSATION_HTTP_ERROR";
  if (conv.failed > 0 && conv.last_status == null) return "CONVERSATION_NETWORK_FAILURE";
  if (conv.last_status === 200 && conv.sse.stream_handoff && !turn.ws.turn_subscription_seen && age != null && age >= 22_000) {
    return turn.http.celsius_ws_user.seen === 0 ? "HANDOFF_WITHOUT_CELSIUS_DISCOVERY" : "HANDOFF_WITHOUT_TURN_WS_SUBSCRIPTION";
  }
  if (conv.last_status === 200 && turn.ws.turn_subscription_seen && turn.ws.done_seen && !turn.dom.assistant_grew_after_click) {
    return "WS_TURN_COMPLETED_WITHOUT_ASSISTANT_DOM";
  }
  if (conv.last_status === 200 && conv.sse.assistant_payload_seen && conv.sse.done && !turn.dom.assistant_grew_after_click) {
    return "HTTP_ASSISTANT_COMPLETED_WITHOUT_ASSISTANT_DOM";
  }
  if (conv.last_status === 200 && turn.ws.turn_subscription_seen && turn.ws.frames_received > 0 && !turn.ws.done_seen && age != null && age >= 60_000) {
    return "WS_TURN_STARTED_BUT_DID_NOT_COMPLETE";
  }
  if (turn.dom.assistant_grew_after_click) return "ASSISTANT_DOM_PROGRESS_OBSERVED";
  return "OBSERVING";
}

function makeSnapshot(outputFile) {
  return {
    schema: "titan_chatgpt_protocol_probe_v1",
    updated_at: nowISO(),
    output_file_class: path.basename(outputFile),
    behavior_mutation: false,
    privacy: {
      raw_urls: false,
      raw_headers: false,
      credentials: false,
      prompt_or_response_text: false,
      identifiers: false,
    },
    process: {
      celsius_seen_total: 0,
      chatgpt_websocket_opened_total: 0,
      chatgpt_websocket_active: 0,
      original_session_consistent_process: null,
      original_device_consistent_process: null,
    },
    turn: blankTurn(),
    classification: "AWAITING_TURN",
  };
}

class ProtocolRecorder {
  constructor(outputFile = process.env.GPTWEB_BROWSER_PROTOCOL_DIAGNOSTIC || DEFAULT_OUTPUT) {
    this.outputFile = path.resolve(outputFile);
    this.snapshot = makeSnapshot(this.outputFile);
    this.processSession = null;
    this.processDevice = null;
    this.turnSession = null;
    this.turnDevice = null;
    this.turnTrace = null;
    this.persistTimer = null;
    this.domTimers = [];
    this.wsSeen = new WeakSet();
    this.pageSeen = new WeakSet();
    this.flush();
  }

  resetTurn() {
    for (const timer of this.domTimers) clearTimeout(timer);
    this.domTimers = [];
    this.turnSession = null;
    this.turnDevice = null;
    this.turnTrace = null;
    this.snapshot.turn = blankTurn();
    this.snapshot.turn.started_at = Date.now();
    this.snapshot.classification = "TYPING_OR_PREPARING";
    this.touch(true);
  }

  beginFill(page) {
    this.resetTurn();
    this.snapshot.turn.fill_started = true;
    void this.sampleDOM(page, "fill");
    this.touch(true);
  }

  endFill(page, ok) {
    this.snapshot.turn.fill_completed = Boolean(ok);
    void this.sampleDOM(page, "fill_complete");
    this.touch(true);
  }

  beginClick(page) {
    if (!this.snapshot.turn.fill_started) this.resetTurn();
    const turn = this.snapshot.turn;
    turn.click_started = true;
    turn.click_at = Date.now();
    turn.celsius_seen_before_click = this.snapshot.process.celsius_seen_total > 0;
    turn.websocket_seen_before_click = this.snapshot.process.chatgpt_websocket_active > 0 || this.snapshot.process.chatgpt_websocket_opened_total > 0;
    void this.sampleDOM(page, "click_before").then(() => {
      if (turn.dom.assistant_count_at_click == null) turn.dom.assistant_count_at_click = turn.dom.assistant_count_max;
      this.touch();
    });
    for (const delay of [1_000, 8_000, 22_000, 60_000, 110_000]) {
      const timer = setTimeout(() => { void this.sampleDOM(page, `after_${delay}`); }, delay);
      timer.unref?.();
      this.domTimers.push(timer);
    }
    this.touch(true);
  }

  endClick(page, ok) {
    this.snapshot.turn.click_completed = Boolean(ok);
    this.snapshot.turn.click_error = !ok;
    void this.sampleDOM(page, "click_after");
    this.touch(true);
  }

  async noteIdentity(request, kind) {
    let headers = {};
    try { headers = await request.allHeaders(); } catch { return; }
    const session = String(headers["oai-session-id"] || "").trim();
    const device = String(headers["oai-device-id"] || "").trim();
    const trace = String(headers["x-oai-turn-trace-id"] || "").trim();
    const t = this.snapshot.turn;

    if (session) {
      t.identity.original_session_present = true;
      if (this.processSession == null) this.processSession = session;
      else if (this.processSession !== session) this.snapshot.process.original_session_consistent_process = false;
      if (this.snapshot.process.original_session_consistent_process == null) this.snapshot.process.original_session_consistent_process = true;
      if (this.turnSession == null) this.turnSession = session;
      else if (this.turnSession !== session) t.identity.original_session_consistent = false;
      if (t.identity.original_session_consistent == null) t.identity.original_session_consistent = true;
    }
    if (device) {
      t.identity.original_device_present = true;
      if (this.processDevice == null) this.processDevice = device;
      else if (this.processDevice !== device) this.snapshot.process.original_device_consistent_process = false;
      if (this.snapshot.process.original_device_consistent_process == null) this.snapshot.process.original_device_consistent_process = true;
      if (this.turnDevice == null) this.turnDevice = device;
      else if (this.turnDevice !== device) t.identity.original_device_consistent = false;
      if (t.identity.original_device_consistent == null) t.identity.original_device_consistent = true;
    }
    if (trace && ["conversation_prepare", "sentinel_prepare", "sentinel_finalize", "conversation"].includes(kind)) {
      t.identity.turn_trace_present = true;
      if (this.turnTrace == null) this.turnTrace = trace;
      else if (this.turnTrace !== trace) t.identity.turn_trace_consistent = false;
      if (t.identity.turn_trace_consistent == null) t.identity.turn_trace_consistent = true;
    }
    this.touch();
  }

  noteRequest(request) {
    const info = classifyChatGPTURL(request.url(), request.method());
    if (!info) return;
    const turn = this.snapshot.turn;
    const stage = turn.http[info.kind];
    if (stage) {
      stage.seen += 1;
      stage.last_namespace = info.namespace;
    }
    if (info.kind === "celsius_ws_user") this.snapshot.process.celsius_seen_total += 1;
    if (info.kind === "conversation" && turn.click_started && turn.click_to_conversation_request_ms == null) {
      turn.click_to_conversation_request_ms = elapsedMs(turn.click_at);
    }
    void this.noteIdentity(request, info.kind);
    this.touch(true);
  }

  noteResponse(response) {
    const request = response.request();
    const info = classifyChatGPTURL(request.url(), request.method());
    if (!info) return;
    const stage = this.snapshot.turn.http[info.kind];
    if (!stage) return;
    stage.last_status = response.status();
    if (info.kind === "conversation") {
      stage.response_headers_seen = true;
      void response.allHeaders().then((headers) => {
        stage.content_type = contentTypeClass(headers);
        this.touch();
      }).catch(() => {});
    }
    this.touch(true);
  }

  noteRequestFailed(request) {
    const info = classifyChatGPTURL(request.url(), request.method());
    if (!info) return;
    const stage = this.snapshot.turn.http[info.kind];
    if (!stage) return;
    stage.failed += 1;
    let failure = null;
    try { failure = request.failure(); } catch { /* ignore */ }
    stage.last_failure_class = safeFailureClass(failure?.errorText || failure);
    this.touch(true);
  }

  async noteRequestFinished(request) {
    const info = classifyChatGPTURL(request.url(), request.method());
    if (!info || !["conversation", "celsius_ws_user", "conversation_prepare", "sentinel_prepare", "sentinel_finalize", "sentinel_requirements"].includes(info.kind)) return;
    const stage = this.snapshot.turn.http[info.kind];
    if (!stage) return;
    if (info.kind === "conversation") stage.request_finished = true;
    let response = null;
    try { response = await request.response(); } catch { /* ignore */ }
    if (!response) { this.touch(); return; }
    try {
      const body = await response.body();
      if (info.kind === "conversation") {
        mergeFlags(stage.sse, scanConversationBody(body));
        stage.body_scanned = true;
      } else if (info.kind === "celsius_ws_user") {
        const text = body.toString("utf8");
        stage.websocket_url_present ||= /"websocket_url"\s*:/.test(text);
      } else if (info.kind === "conversation_prepare") {
        stage.conduit_token_present ||= /"conduit_token"\s*:/.test(body.toString("utf8"));
      } else if (info.kind.startsWith("sentinel_")) {
        const text = body.toString("utf8");
        stage.prepare_token_present ||= /"prepare_token"\s*:/.test(text);
        stage.token_present ||= /"token"\s*:/.test(text);
      }
    } catch {
      if (info.kind === "conversation") stage.body_scanned = false;
    }
    this.touch(true);
  }

  noteWebSocket(ws, page) {
    if (!ws || this.wsSeen.has(ws)) return;
    this.wsSeen.add(ws);
    let isChatGPT = false;
    try { isChatGPT = new URL(ws.url()).hostname === "ws.chatgpt.com"; } catch { /* no raw url retained */ }
    if (!isChatGPT) return;
    this.snapshot.process.chatgpt_websocket_opened_total += 1;
    this.snapshot.process.chatgpt_websocket_active += 1;
    if (this.snapshot.turn.started_at) this.snapshot.turn.ws.chatgpt_socket_opened_after_turn_start = true;
    this.touch(true);

    ws.on("framesent", (event) => {
      const scan = scanWebSocketPayload(event?.payload);
      const t = this.snapshot.turn.ws;
      t.frames_sent += 1;
      t.connect_command_seen ||= scan.connect_command_seen;
      t.turn_subscription_seen ||= scan.turn_subscription_seen;
      t.base_subscriptions = [...new Set([...t.base_subscriptions, ...scan.base_subscriptions])].sort();
      this.touch();
    });
    ws.on("framereceived", (event) => {
      const scan = scanWebSocketPayload(event?.payload);
      const t = this.snapshot.turn.ws;
      t.frames_received += 1;
      t.encoded_item_received += scan.encoded_item_count;
      t.done_seen ||= scan.done_seen;
      void this.sampleDOM(page, "ws_frame");
      this.touch();
    });
    ws.on("socketerror", (error) => {
      this.snapshot.turn.ws.socket_error_class = safeFailureClass(error);
      this.touch(true);
    });
    ws.on("close", () => {
      this.snapshot.process.chatgpt_websocket_active = Math.max(0, this.snapshot.process.chatgpt_websocket_active - 1);
      this.snapshot.turn.ws.closed += 1;
      this.touch(true);
    });
  }

  notePage(page) {
    if (!page || this.pageSeen.has(page)) return;
    this.pageSeen.add(page);
    page.on("request", (request) => this.noteRequest(request));
    page.on("response", (response) => this.noteResponse(response));
    page.on("requestfailed", (request) => this.noteRequestFailed(request));
    page.on("requestfinished", (request) => { void this.noteRequestFinished(request); });
    page.on("websocket", (ws) => this.noteWebSocket(ws, page));
    void this.sampleDOM(page, "page_attach");
  }

  async sampleDOM(page, reason) {
    if (!page) return;
    try {
      const state = await page.evaluate(() => {
        const assistants = document.querySelectorAll('[data-message-author-role="assistant"]').length;
        const stop = document.querySelector('[data-testid="stop-button"], #composer-submit-button[data-testid="stop-button"], button[aria-label*="Stop" i]') !== null;
        const prompt = document.querySelector('#prompt-textarea, [data-testid="prompt-textarea"], [contenteditable="true"][role="textbox"], textarea');
        let promptEmpty = null;
        if (prompt) {
          const value = typeof prompt.value === "string" ? prompt.value : (prompt.innerText || prompt.textContent || "");
          promptEmpty = String(value || "").trim().length === 0;
        }
        return {
          assistants,
          stop,
          promptEmpty,
          login: document.querySelector('a[href*="/auth/login"], a[href*="/login"]') !== null,
          pathname: location.pathname,
        };
      });
      const dom = this.snapshot.turn.dom;
      dom.assistant_count_max = Math.max(dom.assistant_count_max, Number(state.assistants) || 0);
      if (this.snapshot.turn.click_started && dom.assistant_count_at_click != null && dom.assistant_count_max > dom.assistant_count_at_click) dom.assistant_grew_after_click = true;
      dom.stop_button_seen ||= Boolean(state.stop);
      if (this.snapshot.turn.click_started && typeof state.promptEmpty === "boolean") dom.prompt_empty_after_click = state.promptEmpty;
      dom.login_link_seen ||= Boolean(state.login);
      dom.page_kind = state.pathname === "/" ? "home" : String(state.pathname || "").startsWith("/c/") ? "conversation" : "other";
      if (this.snapshot.turn.click_started && dom.assistant_count_at_click == null && reason === "click_before") dom.assistant_count_at_click = Number(state.assistants) || 0;
    } catch {
      // Diagnostics are best-effort and must never alter browser behavior.
    }
    this.touch();
  }

  touch(immediate = false) {
    this.snapshot.updated_at = nowISO();
    this.snapshot.classification = classifyProtocolSnapshot(this.snapshot);
    if (immediate) return this.flush();
    if (this.persistTimer) return;
    this.persistTimer = setTimeout(() => {
      this.persistTimer = null;
      this.flush();
    }, 100);
    this.persistTimer.unref?.();
  }

  flush() {
    this.snapshot.updated_at = nowISO();
    this.snapshot.classification = classifyProtocolSnapshot(this.snapshot);
    try {
      fs.mkdirSync(path.dirname(this.outputFile), { recursive: true });
      const temp = `${this.outputFile}.tmp`;
      fs.writeFileSync(temp, JSON.stringify(this.snapshot, null, 2), { encoding: "utf8", mode: 0o600 });
      fs.renameSync(temp, this.outputFile);
    } catch {
      // Never fail relay startup because a diagnostic file cannot be written.
    }
  }
}

function wrapLocator(locator, kind, page, recorder) {
  if (!locator) return locator;
  return new Proxy(locator, {
    get(target, property) {
      if (property === "first") return () => wrapLocator(target.first(), kind, page, recorder);
      if (property === "fill" && kind === "prompt") {
        return async (...args) => {
          recorder.beginFill(page);
          try {
            const result = await target.fill(...args);
            recorder.endFill(page, true);
            return result;
          } catch (error) {
            recorder.endFill(page, false);
            throw error;
          }
        };
      }
      if (property === "click" && kind === "send") {
        return async (...args) => {
          recorder.beginClick(page);
          try {
            const result = await target.click(...args);
            recorder.endClick(page, true);
            return result;
          } catch (error) {
            recorder.endClick(page, false);
            throw error;
          }
        };
      }
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
}

function wrapPage(page, recorder) {
  if (!page || pageWrappers.has(page)) return pageWrappers.get(page) || page;
  recorder.notePage(page);
  const proxy = new Proxy(page, {
    get(target, property) {
      if (property === "locator") {
        return (selector, ...args) => {
          const locator = target.locator(selector, ...args);
          if (selector === LEGACY_PROMPT_SELECTOR) return wrapLocator(locator, "prompt", target, recorder);
          if (selector === LEGACY_SEND_SELECTOR) return wrapLocator(locator, "send", target, recorder);
          return locator;
        };
      }
      if (property === "context") return () => target.context();
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  pageWrappers.set(page, proxy);
  return proxy;
}

function wrapContext(context, recorder) {
  if (!context || contextWrappers.has(context)) return contextWrappers.get(context) || context;
  try {
    for (const page of context.pages()) recorder.notePage(page);
    context.on("page", (page) => recorder.notePage(page));
  } catch { /* best-effort observer */ }
  const proxy = new Proxy(context, {
    get(target, property) {
      if (property === "pages") return () => target.pages().map((page) => wrapPage(page, recorder));
      if (property === "newPage") return async (...args) => wrapPage(await target.newPage(...args), recorder);
      if (property === "on") {
        return (event, listener) => {
          if (event === "page") return target.on(event, (page) => listener(wrapPage(page, recorder)));
          return target.on(event, listener);
        };
      }
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  contextWrappers.set(context, proxy);
  return proxy;
}

function wrapBrowserType(browserType, recorder) {
  if (!browserType || browserTypeWrappers.has(browserType)) return browserTypeWrappers.get(browserType) || browserType;
  const proxy = new Proxy(browserType, {
    get(target, property) {
      if (property === "launchPersistentContext") return async (...args) => wrapContext(await target.launchPersistentContext(...args), recorder);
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

export function installProtocolFlightRecorderRequireHook(options = {}) {
  if (hookInstalled) return () => {};
  const recorder = new ProtocolRecorder(options.outputFile);
  hookInstalled = true;
  originalLoad = Module._load;
  Module._load = function protocolRecorderLoad(request, parent, isMain) {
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

export { ProtocolRecorder };
