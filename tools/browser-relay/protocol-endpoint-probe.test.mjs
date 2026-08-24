import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";
import test from "node:test";
import { EndpointProtocolRecorder, classifyProtocolEndpoint, installProtocolEndpointProbeRequireHook } from "./protocol-endpoint-probe.mjs";

test("classifies f and singular conversation endpoints without retaining URLs", () => {
  assert.deepEqual(classifyProtocolEndpoint("https://chatgpt.com/backend-anon/f/conversation", "POST"), { kind: "conversation", variant: "f", namespace: "anon" });
  assert.deepEqual(classifyProtocolEndpoint("https://chatgpt.com/backend-api/conversation", "POST"), { kind: "conversation", variant: "singular", namespace: "api" });
  assert.deepEqual(classifyProtocolEndpoint("https://chatgpt.com/conversation", "POST"), { kind: "conversation", variant: "singular", namespace: "root" });
  assert.deepEqual(classifyProtocolEndpoint("https://chatgpt.com/sentinel/chat-requirements/prepare", "POST"), { kind: "sentinel_prepare", variant: null, namespace: "root" });
  assert.equal(classifyProtocolEndpoint("https://chatgpt.com/backend-api/conversation/abc", "POST"), null);
  assert.equal(classifyProtocolEndpoint("https://example.com/backend-api/conversation", "POST"), null);
});

test("records only structural endpoint variants and namespaces", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "endpoint-probe-test-"));
  const output = path.join(root, "diag.json");
  const recorder = new EndpointProtocolRecorder(output);
  const fake = (url, method = "POST") => ({ url: () => url, method: () => method });
  recorder.noteRequest(fake("https://chatgpt.com/backend-api/conversation?x=secret"));
  recorder.noteRequest(fake("https://chatgpt.com/sentinel/chat-requirements/finalize"));
  const text = fs.readFileSync(output, "utf8");
  const parsed = JSON.parse(text);
  assert.equal(parsed.main_conversation_posts_total, 1);
  assert.equal(parsed.last_main_conversation_variant, "singular");
  assert.equal(parsed.last_main_conversation_namespace, "api");
  assert.equal(parsed.sentinel_finalize.root, 1);
  assert.equal(text.includes("secret"), false);
  assert.equal(parsed.behavior_mutation, false);
  fs.rmSync(root, { recursive: true, force: true });
});

test("require hook returns the original context and only adds a request listener", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "endpoint-hook-test-"));
  const moduleDir = path.join(root, "node_modules", "playwright-core");
  fs.mkdirSync(moduleDir, { recursive: true });
  fs.writeFileSync(path.join(moduleDir, "index.js"), `
const { EventEmitter } = require('node:events');
const context = new EventEmitter();
context.marker = 91;
const chromium = { async launchPersistentContext() { return context; } };
module.exports = { chromium, context, sentinel: 44 };
`);
  const output = path.join(root, "diag.json");
  const localRequire = createRequire(path.join(root, "entry.cjs"));
  const restore = installProtocolEndpointProbeRequireHook({ outputFile: output });
  try {
    const playwright = localRequire("playwright-core");
    assert.equal(playwright.sentinel, 44);
    const context = await playwright.chromium.launchPersistentContext("unused");
    assert.equal(context, playwright.context);
    assert.equal(context.marker, 91);
    context.emit("request", { url: () => "https://chatgpt.com/backend-api/conversation", method: () => "POST" });
  } finally { restore(); }
  const parsed = JSON.parse(fs.readFileSync(output, "utf8"));
  assert.equal(parsed.conversation.singular.api, 1);
  fs.rmSync(root, { recursive: true, force: true });
});
