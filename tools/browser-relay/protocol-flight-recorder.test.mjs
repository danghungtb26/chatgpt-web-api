import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";
import test from "node:test";
import {
  ProtocolRecorder,
  classifyChatGPTURL,
  classifyProtocolSnapshot,
  installProtocolFlightRecorderRequireHook,
  scanConversationBody,
  scanWebSocketPayload,
} from "./protocol-flight-recorder.mjs";

test("classifies only protocol-relevant ChatGPT endpoints without retaining URLs", () => {
  assert.deepEqual(
    classifyChatGPTURL("https://chatgpt.com/backend-anon/f/conversation", "POST"),
    { kind: "conversation", namespace: "anon" },
  );
  assert.deepEqual(
    classifyChatGPTURL("https://chatgpt.com/backend-api/celsius/ws/user", "GET"),
    { kind: "celsius_ws_user", namespace: "api" },
  );
  assert.equal(classifyChatGPTURL("https://example.com/backend-api/f/conversation", "POST"), null);
});

test("conversation scanner records handoff structure but no identifiers or text", () => {
  const body = [
    'data: {"type":"resume_conversation_token","conversation_id":"secret-conv","token":"secret.jwt"}',
    'data: {"type":"stream_handoff","options":[{"type":"subscribe_ws_topic","topic_id":"conversation-turn-secret"}]}',
    'data: [DONE]',
  ].join("\n\n");
  const result = scanConversationBody(body);
  assert.equal(result.resume_conversation_token, true);
  assert.equal(result.stream_handoff, true);
  assert.equal(result.conversation_id_present, true);
  assert.equal(result.turn_topic_present, true);
  assert.equal(result.done, true);
  assert.equal(JSON.stringify(result).includes("secret"), false);
});

test("websocket scanner recognizes SPA connect, base subscriptions, turn subscription, and encoded SSE", () => {
  const sent = JSON.stringify([
    { id: 1, command: { type: "connect" } },
    { id: 2, command: { type: "subscribe", topic_id: "calpico-chatgpt" } },
    { id: 3, command: { type: "subscribe", topic_id: "conversation-turn-secret" } },
  ]);
  const sentScan = scanWebSocketPayload(sent);
  assert.equal(sentScan.connect_command_seen, true);
  assert.deepEqual(sentScan.base_subscriptions, ["calpico-chatgpt"]);
  assert.equal(sentScan.turn_subscription_seen, true);
  assert.equal(JSON.stringify(sentScan).includes("secret"), false);

  const received = JSON.stringify({
    type: "message",
    topic_id: "conversation-turn-secret",
    payload: { payload: { encoded_item: "data: {\\\"v\\\":\\\"answer secret\\\"}\\n\\ndata: [DONE]\\n" } },
  });
  const recvScan = scanWebSocketPayload(received);
  assert.equal(recvScan.encoded_item_count, 1);
  assert.equal(recvScan.done_seen, true);
  assert.equal(JSON.stringify(recvScan).includes("secret"), false);
});

test("classification separates no-post, HTTP error, handoff failure, and completed-WS render failure", () => {
  const base = {
    turn: {
      fill_started: true,
      click_started: true,
      click_completed: true,
      click_at: Date.now() - 30_000,
      dom: { assistant_grew_after_click: false },
      http: {
        conversation: { seen: 0, last_status: null, failed: 0, sse: {} },
        celsius_ws_user: { seen: 0 },
      },
      ws: { turn_subscription_seen: false, frames_received: 0, done_seen: false },
    },
  };
  assert.equal(classifyProtocolSnapshot(base), "CLICK_COMPLETED_WITHOUT_CONVERSATION_POST");

  base.turn.http.conversation.seen = 1;
  base.turn.http.conversation.last_status = 403;
  assert.equal(classifyProtocolSnapshot(base), "CONVERSATION_HTTP_ERROR");

  base.turn.http.conversation.last_status = 200;
  base.turn.http.conversation.sse = { stream_handoff: true };
  assert.equal(classifyProtocolSnapshot(base), "HANDOFF_WITHOUT_CELSIUS_DISCOVERY");

  base.turn.http.celsius_ws_user.seen = 1;
  base.turn.ws.turn_subscription_seen = true;
  base.turn.ws.frames_received = 3;
  base.turn.ws.done_seen = true;
  assert.equal(classifyProtocolSnapshot(base), "WS_TURN_COMPLETED_WITHOUT_ASSISTANT_DOM");
});

test("recorder output contains structural facts only", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "protocol-flight-recorder-test-"));
  const output = path.join(root, "diag.json");
  const recorder = new ProtocolRecorder(output);
  recorder.flush();
  const text = fs.readFileSync(output, "utf8");
  const parsed = JSON.parse(text);
  assert.equal(parsed.schema, "titan_chatgpt_protocol_probe_v1");
  assert.equal(parsed.behavior_mutation, false);
  assert.equal(parsed.privacy.raw_urls, false);
  assert.equal(parsed.privacy.raw_headers, false);
  assert.equal(parsed.privacy.prompt_or_response_text, false);
  fs.rmSync(root, { recursive: true, force: true });
});

test("require hook observes a fake Playwright turn without changing launch or click behavior", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "protocol-flight-hook-test-"));
  const moduleDir = path.join(root, "node_modules", "playwright-core");
  fs.mkdirSync(moduleDir, { recursive: true });
  fs.writeFileSync(path.join(moduleDir, "index.js"), `
const { EventEmitter } = require('node:events');
class FakePage extends EventEmitter {
  constructor() { super(); this.clicked = 0; this.filled = 0; }
  url() { return 'https://chatgpt.com/'; }
  async evaluate() { return { assistants: 0, stop: false, promptEmpty: true, login: false, pathname: '/' }; }
  locator(selector) {
    const page = this;
    return {
      first() { return this; },
      async fill() { page.filled++; },
      async click() { page.clicked++; },
      async count() { return 0; },
      async isEnabled() { return true; },
      async waitFor() {},
    };
  }
  context() { return context; }
}
const page = new FakePage();
class FakeContext extends EventEmitter {
  pages() { return [page]; }
  async newPage() { return page; }
  async close() {}
}
const context = new FakeContext();
const chromium = { async launchPersistentContext() { return context; } };
module.exports = { chromium, page, context, sentinel: 73 };
`);
  const output = path.join(root, "diag.json");
  const localRequire = createRequire(path.join(root, "entry.cjs"));
  const restore = installProtocolFlightRecorderRequireHook({ outputFile: output });
  try {
    const playwright = localRequire("playwright-core");
    assert.equal(playwright.sentinel, 73);
    const context = await playwright.chromium.launchPersistentContext("unused");
    const page = context.pages()[0];
    await page.locator("#prompt-textarea").first().fill("not retained");
    await page.locator('button[data-testid="send-button"]').first().click();
    assert.equal(playwright.page.filled, 1);
    assert.equal(playwright.page.clicked, 1);

    const request = {
      url: () => "https://chatgpt.com/backend-anon/f/conversation",
      method: () => "POST",
      allHeaders: async () => ({ "oai-session-id": "private-session", "oai-device-id": "private-device", "x-oai-turn-trace-id": "private-trace" }),
      failure: () => null,
      response: async () => response,
    };
    const response = {
      request: () => request,
      status: () => 200,
      allHeaders: async () => ({ "content-type": "text/event-stream" }),
      body: async () => Buffer.from('data: {"type":"stream_handoff","conversation_id":"private-conv","options":[{"type":"subscribe_ws_topic","topic_id":"conversation-turn-private"}]}\\n\\ndata: [DONE]\\n'),
    };
    playwright.page.emit("request", request);
    playwright.page.emit("response", response);
    playwright.page.emit("requestfinished", request);
    await new Promise((resolve) => setTimeout(resolve, 25));
  } finally {
    restore();
  }
  const text = fs.readFileSync(output, "utf8");
  const parsed = JSON.parse(text);
  assert.equal(parsed.turn.fill_completed, true);
  assert.equal(parsed.turn.click_completed, true);
  assert.equal(parsed.turn.http.conversation.seen, 1);
  assert.equal(parsed.turn.http.conversation.last_status, 200);
  assert.equal(parsed.turn.http.conversation.sse.stream_handoff, true);
  for (const forbidden of ["not retained", "private-session", "private-device", "private-trace", "private-conv", "private"]) {
    assert.equal(text.includes(forbidden), false, forbidden);
  }
  fs.rmSync(root, { recursive: true, force: true });
});
