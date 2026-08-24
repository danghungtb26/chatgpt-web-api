import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";
import test from "node:test";
import { installAssistantNetworkRescueRequireHook, wrapContext } from "./assistant-network-rescue.mjs";

function fixture() {
  const listeners = new Map();
  let clicked = false;
  const realAssistant = {
    async count() { return 0; },
    last() { return { locator() { return { async count() { return 0; } }; }, async evaluate() { return ""; } }; },
  };
  const send = {
    first() { return send; },
    async click() { clicked = true; },
    async waitFor() {},
    async isEnabled() { return true; },
  };
  const page = {
    url() { return "https://chatgpt.com/"; },
    locator(selector) {
      if (selector === '[data-message-author-role="assistant"]') return realAssistant;
      if (selector === 'button[data-testid="send-button"]') return send;
      return { async count() { return 0; } };
    },
    async waitForFunction() { throw new Error("legacy DOM never appeared"); },
    context() { return context; },
  };
  const context = {
    pages() { return [page]; },
    async newPage() { return page; },
    on(event, listener) {
      const list = listeners.get(event) || [];
      list.push(listener);
      listeners.set(event, list);
      return context;
    },
  };
  const emit = async (event, value) => {
    for (const listener of listeners.get(event) || []) await listener(value);
    await new Promise((resolve) => setImmediate(resolve));
  };
  return { context, emit, get clicked() { return clicked; } };
}

function response(body) {
  return {
    url() { return "https://chatgpt.com/backend-api/f/conversation"; },
    request() { return { method() { return "POST"; } }; },
    async body() { return Buffer.from(body); },
  };
}

test("network response unlocks the legacy assistant wait and supplies assistant text", async () => {
  const f = fixture();
  const context = wrapContext(f.context);
  const page = context.pages()[0];
  const assistants = page.locator('[data-message-author-role="assistant"]');
  const send = page.locator('button[data-testid="send-button"]').first();
  await send.click();
  assert.equal(f.clicked, true);

  const waiting = page.waitForFunction(
    () => document.querySelectorAll('[data-message-author-role="assistant"]').length > 0,
    0,
    { timeout: 500 },
  );
  await f.emit("response", response('data: {"message":{"author":{"role":"assistant"},"content":{"parts":["captured answer"]}},"conversation_id":"conv_87654321"}\n\ndata: [DONE]\n'));
  await waiting;

  const last = assistants.last();
  const body = last.locator('[data-message-content]');
  assert.equal(await body.count(), 1);
  assert.equal(await body.first().innerText(), "captured answer");
});

test("existing conversation pages do not require the removed legacy assistant DOM before submission", async () => {
  const f = fixture();
  f.context.pages()[0].url = () => "https://chatgpt.com/c/abcdefgh1234";
  const page = wrapContext(f.context).pages()[0];
  assert.equal(await page.locator('[data-message-author-role="assistant"]').count(), 1);
});

test("require hook wraps playwright without mutating the exported module", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "assistant-network-rescue-hook-"));
  const moduleDir = path.join(root, "node_modules", "playwright-core");
  fs.mkdirSync(moduleDir, { recursive: true });
  fs.writeFileSync(path.join(moduleDir, "index.js"), `
const listeners = new Map();
const page = {
  url() { return 'https://chatgpt.com/'; },
  locator(selector) {
    if (selector === '[data-message-author-role="assistant"]') return { async count() { return 0; }, last() { return this; } };
    return { first() { return this; }, async click() {}, async count() { return 0; } };
  },
  context() { return context; },
};
const context = {
  pages() { return [page]; },
  async newPage() { return page; },
  on(event, listener) { const list = listeners.get(event) || []; list.push(listener); listeners.set(event, list); return context; },
};
const chromium = { async launchPersistentContext() { return context; } };
module.exports = { chromium, sentinel: 42 };
`);
  const localRequire = createRequire(path.join(root, "entry.cjs"));
  const restore = installAssistantNetworkRescueRequireHook();
  try {
    const playwright = localRequire("playwright-core");
    assert.equal(playwright.sentinel, 42);
    const context = await playwright.chromium.launchPersistentContext("unused");
    assert.equal(context.pages().length, 1);
  } finally {
    restore();
    fs.rmSync(root, { recursive: true, force: true });
  }
});
