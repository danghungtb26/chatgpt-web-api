import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const Module = require("node:module");

export const LEGACY_PROMPT_SELECTOR = "#prompt-textarea";
export const LEGACY_SEND_SELECTOR = 'button[data-testid="send-button"]';

const PROMPT_SELECTORS = [
  "#prompt-textarea",
  '[data-testid="prompt-textarea"]',
  'textarea[name="prompt-textarea"]',
  'main [contenteditable="true"][role="textbox"]',
  '[contenteditable="true"][role="textbox"]',
  'main textarea',
  '[aria-label="Chat with ChatGPT"]',
  '[aria-label="與 ChatGPT 聊天"]',
  '[aria-label="与 ChatGPT 聊天"]',
];

const SEND_SELECTORS = [
  '#composer-submit-button[data-testid="send-button"]',
  "#composer-submit-button",
  'button[data-testid="send-button"]',
  'button[aria-label*="Send" i]',
  'button[aria-label*="傳送"]',
  'button[aria-label*="發送"]',
  'button[aria-label*="发送"]',
];

const moduleWrappers = new WeakMap();
const browserTypeWrappers = new WeakMap();
const contextWrappers = new WeakMap();
const pageWrappers = new WeakMap();
let hookInstalled = false;
let originalLoad = null;

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function firstCandidate(page, selectors, state = "visible") {
  for (const selector of selectors) {
    const candidate = page.locator(selector).first();
    try {
      if (state === "attached") {
        if (await candidate.count() > 0) return candidate;
      } else if (await candidate.isVisible()) {
        return candidate;
      }
    } catch {
      // A stale DOM node is equivalent to an absent candidate; continue scanning.
    }
  }
  return null;
}

async function promptDiagnostic(page) {
  const state = await page.evaluate(() => ({
    textareas: document.querySelectorAll("textarea").length,
    contenteditables: document.querySelectorAll('[contenteditable="true"]').length,
    promptIds: document.querySelectorAll('#prompt-textarea, [data-testid="prompt-textarea"]').length,
    submitIds: document.querySelectorAll('#composer-submit-button, button[data-testid="send-button"]').length,
    loginLinks: document.querySelectorAll('a[href*="/auth/login"], a[href*="/login"]').length,
  })).catch(() => ({ textareas: -1, contenteditables: -1, promptIds: -1, submitIds: -1, loginLinks: -1 }));
  let pageKind = "other";
  try {
    const pathname = new URL(page.url()).pathname;
    pageKind = pathname === "/" ? "home" : pathname.startsWith("/c/") ? "conversation" : "other";
  } catch {
    // Keep diagnostics credential-free and URL-free.
  }
  return `page=${pageKind}, textareas=${state.textareas}, contenteditables=${state.contenteditables}, prompt_controls=${state.promptIds}, submit_controls=${state.submitIds}, login_links=${state.loginLinks}`;
}

async function waitCandidate(page, selectors, state, timeout) {
  const deadline = Date.now() + Math.max(0, timeout);
  do {
    const candidate = await firstCandidate(page, selectors, state);
    if (candidate) return candidate;
    await sleep(100);
  } while (Date.now() < deadline);
  return null;
}

async function editorText(locator) {
  return locator.evaluate((element) => {
    if (typeof element.value === "string") return element.value.trim();
    return String(element.innerText || element.textContent || "").trim();
  }).catch(() => "");
}

async function isRichContentEditable(locator) {
  return locator.evaluate((element) => {
    const tagName = String(element.tagName || "").toLowerCase();
    if (tagName === "input" || tagName === "textarea") return false;
    return Boolean(element.isContentEditable || element.getAttribute?.("contenteditable") === "true");
  }).catch(() => false);
}

async function generationStarted(page, prompt, previousText) {
  const stop = await firstCandidate(page, [
    '#composer-submit-button[data-testid="stop-button"]',
    'button[data-testid="stop-button"]',
  ]);
  if (stop) return true;
  const currentText = await editorText(prompt);
  return Boolean(previousText && currentText !== previousText);
}

function createCompositeLocator(page, kind) {
  const selectors = kind === "prompt" ? PROMPT_SELECTORS : SEND_SELECTORS;
  let promptReloadAttempted = false;

  const composite = {
    first() {
      return composite;
    },

    async waitFor(options = {}) {
      const state = options.state === "attached" ? "attached" : "visible";
      const timeout = Number.isFinite(options.timeout) ? options.timeout : 30_000;
      let candidate = await waitCandidate(page, selectors, state, timeout);
      if (candidate) return;

      if (kind === "prompt" && !promptReloadAttempted) {
        promptReloadAttempted = true;
        await page.reload({ waitUntil: "domcontentloaded", timeout: 60_000 }).catch(() => {});
        candidate = await waitCandidate(page, selectors, state, 30_000);
        if (candidate) return;
      }

      if (kind === "send") {
        // Current ChatGPT can submit from the focused composer with Enter even if
        // the submit control changed shape. Let click() take that safe fallback.
        const prompt = await firstCandidate(page, PROMPT_SELECTORS, "visible");
        if (prompt) return;
      }

      throw new Error(`ChatGPT ${kind} unavailable (${await promptDiagnostic(page)})`);
    },

    async isEnabled() {
      const candidate = await firstCandidate(page, selectors, "visible");
      if (candidate) return candidate.isEnabled().catch(() => false);
      if (kind !== "send") return false;
      return Boolean(await firstCandidate(page, PROMPT_SELECTORS, "visible"));
    },

    async fill(value) {
      if (kind !== "prompt") throw new Error("fill is only valid for the ChatGPT prompt locator");
      let candidate = await firstCandidate(page, selectors, "visible");
      if (!candidate) {
        await composite.waitFor({ state: "visible", timeout: 10_000 });
        candidate = await firstCandidate(page, selectors, "visible");
      }
      if (!candidate) throw new Error(`ChatGPT prompt unavailable (${await promptDiagnostic(page)})`);
      if (await isRichContentEditable(candidate)) {
        await candidate.click();
        await page.keyboard.press(process.platform === "darwin" ? "Meta+A" : "Control+A");
        await page.keyboard.press("Backspace");
        return candidate.pressSequentially(value);
      }
      return candidate.fill(value);
    },

    async click(options) {
      if (kind !== "send") throw new Error("click is only valid for the ChatGPT send locator");
      const candidate = await firstCandidate(page, selectors, "visible");
      if (candidate && await candidate.isEnabled().catch(() => false)) return candidate.click(options);

      const prompt = await firstCandidate(page, PROMPT_SELECTORS, "visible");
      if (!prompt) throw new Error(`ChatGPT send unavailable (${await promptDiagnostic(page)})`);

      const before = await editorText(prompt);
      await prompt.focus().catch(() => {});
      await page.keyboard.press("Enter");
      await sleep(800);
      if (await generationStarted(page, prompt, before)) return;

      // requestSubmit is only attempted when Enter produced no observable submit
      // signal and the editor still contains the same text, avoiding replay of an
      // accepted generation.
      const afterEnter = await editorText(prompt);
      if (before && afterEnter === before) {
        await prompt.evaluate((element) => {
          const form = element.closest("form");
          if (form && typeof form.requestSubmit === "function") form.requestSubmit();
        }).catch(() => {});
        await sleep(500);
        if (await generationStarted(page, prompt, before)) return;
      }

      throw new Error(`ChatGPT send control did not submit (${await promptDiagnostic(page)})`);
    },
  };

  return composite;
}

export function wrapComposerPage(page) {
  if (!page || pageWrappers.has(page)) return pageWrappers.get(page) || page;
  const proxy = new Proxy(page, {
    get(target, property) {
      if (property === "locator") {
        return (selector, ...args) => {
          if (selector === LEGACY_PROMPT_SELECTOR) return createCompositeLocator(target, "prompt");
          if (selector === LEGACY_SEND_SELECTOR) return createCompositeLocator(target, "send");
          return target.locator(selector, ...args);
        };
      }
      if (property === "context") return () => wrapComposerContext(target.context());
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  pageWrappers.set(page, proxy);
  return proxy;
}

export function wrapComposerContext(context) {
  if (!context || contextWrappers.has(context)) return contextWrappers.get(context) || context;
  const proxy = new Proxy(context, {
    get(target, property) {
      if (property === "pages") return () => target.pages().map(wrapComposerPage);
      if (property === "newPage") return async (...args) => wrapComposerPage(await target.newPage(...args));
      if (property === "on") {
        return (event, listener) => {
          if (event === "page") return target.on(event, (page) => listener(wrapComposerPage(page)));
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

function wrapBrowserType(browserType) {
  if (!browserType || browserTypeWrappers.has(browserType)) return browserTypeWrappers.get(browserType) || browserType;
  const proxy = new Proxy(browserType, {
    get(target, property) {
      if (property === "launchPersistentContext") {
        return async (...args) => wrapComposerContext(await target.launchPersistentContext(...args));
      }
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  browserTypeWrappers.set(browserType, proxy);
  return proxy;
}

function wrapPlaywrightModule(playwright) {
  if (!playwright || moduleWrappers.has(playwright)) return moduleWrappers.get(playwright) || playwright;
  const proxy = new Proxy(playwright, {
    get(target, property) {
      if (property === "chromium") return wrapBrowserType(target.chromium);
      return Reflect.get(target, property, target);
    },
  });
  moduleWrappers.set(playwright, proxy);
  return proxy;
}

export function installComposerRescueRequireHook() {
  if (hookInstalled) return () => {};
  hookInstalled = true;
  originalLoad = Module._load;
  Module._load = function composerRescueLoad(request, parent, isMain) {
    const loaded = originalLoad.call(this, request, parent, isMain);
    if (request === "playwright-core" || request === "playwright") return wrapPlaywrightModule(loaded);
    return loaded;
  };
  return () => {
    if (!hookInstalled) return;
    Module._load = originalLoad;
    originalLoad = null;
    hookInstalled = false;
  };
}
