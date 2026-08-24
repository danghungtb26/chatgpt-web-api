import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";
import test from "node:test";
import { LEGACY_PROMPT_SELECTOR, LEGACY_SEND_SELECTOR, installComposerRescueRequireHook, wrapComposerPage } from "./composer-rescue.mjs";

function fakeLocator(state, selector) {
  return {
    first() { return this; },
    async count() { return state.present.has(selector) ? 1 : 0; },
    async isVisible() { return state.visible.has(selector); },
    async isEnabled() { return !state.disabled.has(selector); },
    async fill(value) { state.fillCalls++; state.text = value; },
    async focus() { state.focused = selector; },
    async click() { state.clicked = selector; if (state.clearOnClick) state.text = ""; },
    async pressSequentially(value) { state.sequentialCalls++; state.text = value; },
    async evaluate(fn) {
      const rich = state.contentEditable.has(selector);
      const element = {
        tagName: rich ? "DIV" : "TEXTAREA",
        isContentEditable: rich,
        getAttribute(name) { return name === "contenteditable" && rich ? "true" : null; },
        value: rich ? undefined : state.text,
        innerText: state.text,
        textContent: state.text,
        closest() { return { requestSubmit() { state.submitted = true; state.text = ""; } }; },
      };
      return fn(element);
    },
  };
}

function fakePage(state) {
  return {
    locator(selector) { return fakeLocator(state, selector); },
    async reload() { state.reloaded++; if (state.showPromptAfterReload) { state.present.add("#prompt-textarea"); state.visible.add("#prompt-textarea"); } },
    url() { return "https://chatgpt.com/"; },
    async evaluate() { return { textareas: 0, contenteditables: 0, promptIds: 0, submitIds: 0, loginLinks: 0 }; },
    keyboard: {
      async press(key) {
        state.keys.push(key);
        state.key = key;
        if (key === "Backspace") state.text = "";
        if (state.enterSubmits && key === "Enter") state.text = "";
      },
    },
    context() { return null; },
  };
}

function state() {
  return {
    present: new Set(), visible: new Set(), disabled: new Set(), contentEditable: new Set(), text: "", clicked: null,
    key: null, keys: [], focused: null, submitted: false, reloaded: 0, enterSubmits: false, showPromptAfterReload: false,
    fillCalls: 0, sequentialCalls: 0, clearOnClick: false,
  };
}

test("current composer submit id satisfies the legacy send locator", async () => {
  const s = state();
  s.present.add("#composer-submit-button");
  s.visible.add("#composer-submit-button");
  s.clearOnClick = true;
  const page = wrapComposerPage(fakePage(s));
  const send = page.locator(LEGACY_SEND_SELECTOR).first();
  await send.waitFor({ state: "visible", timeout: 10 });
  assert.equal(await send.isEnabled(), true);
  await send.click();
  assert.equal(s.clicked, "#composer-submit-button");
});

test("send falls back to Enter when the button shape disappears", async () => {
  const s = state();
  s.present.add("#prompt-textarea");
  s.visible.add("#prompt-textarea");
  s.text = "hello";
  s.enterSubmits = true;
  const page = wrapComposerPage(fakePage(s));
  const send = page.locator(LEGACY_SEND_SELECTOR).first();
  await send.waitFor({ state: "visible", timeout: 10 });
  assert.equal(await send.isEnabled(), true);
  await send.click();
  assert.equal(s.key, "Enter");
  assert.equal(s.text, "");
});

test("prompt recovery reloads once and accepts the current editor", async () => {
  const s = state();
  s.showPromptAfterReload = true;
  const page = wrapComposerPage(fakePage(s));
  const prompt = page.locator(LEGACY_PROMPT_SELECTOR).first();
  await prompt.waitFor({ state: "visible", timeout: 1 });
  await prompt.fill("recovered");
  assert.equal(s.reloaded, 1);
  assert.equal(s.text, "recovered");
  assert.equal(s.fillCalls, 1);
  assert.equal(s.sequentialCalls, 0);
});

test("rich prompt uses native sequential keyboard events instead of fill", async () => {
  const s = state();
  s.present.add("#prompt-textarea");
  s.visible.add("#prompt-textarea");
  s.contentEditable.add("#prompt-textarea");
  s.text = "stale";
  const page = wrapComposerPage(fakePage(s));
  const prompt = page.locator(LEGACY_PROMPT_SELECTOR).first();
  await prompt.fill("native input");
  assert.equal(s.clicked, "#prompt-textarea");
  assert.equal(s.fillCalls, 0);
  assert.equal(s.sequentialCalls, 1);
  assert.deepEqual(s.keys.slice(-2), [process.platform === "darwin" ? "Meta+A" : "Control+A", "Backspace"]);
  assert.equal(s.text, "native input");
});

test("require hook wraps playwright without mutating its exported browser type", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "composer-rescue-hook-"));
  const moduleDir = path.join(root, "node_modules", "playwright-core");
  fs.mkdirSync(moduleDir, { recursive: true });
  fs.writeFileSync(path.join(moduleDir, "index.js"), `
const state = { clicked: false };
const page = {
  locator(selector) { return {
    first() { return this; },
    async count() { return selector === '#composer-submit-button' ? 1 : 0; },
    async isVisible() { return selector === '#composer-submit-button'; },
    async isEnabled() { return true; },
    async click() { state.clicked = true; },
  }; },
  context() { return context; },
};
const context = { pages() { return [page]; }, async newPage() { return page; } };
const chromium = { async launchPersistentContext() { return context; } };
module.exports = { chromium, state };
`);
  const localRequire = createRequire(path.join(root, "entry.cjs"));
  const restore = installComposerRescueRequireHook();
  try {
    const playwright = localRequire("playwright-core");
    const context = await playwright.chromium.launchPersistentContext("unused");
    const page = context.pages()[0];
    const send = page.locator(LEGACY_SEND_SELECTOR).first();
    await send.waitFor({ state: "visible", timeout: 10 });
    await send.click();
    assert.equal(playwright.state.clicked, true);
  } finally {
    restore();
    fs.rmSync(root, { recursive: true, force: true });
  }
});
