import { createRequire } from "node:module";
import { parseConversationStream } from "./conversation-stream.mjs";

const require = createRequire(import.meta.url);
const Module = require("node:module");

const LEGACY_ASSISTANT_SELECTOR = '[data-message-author-role="assistant"]';
const LEGACY_SEND_SELECTOR = 'button[data-testid="send-button"]';

const moduleWrappers = new WeakMap();
const browserTypeWrappers = new WeakMap();
const contextWrappers = new WeakMap();
const pageWrappers = new WeakMap();
let hookInstalled = false;
let originalLoad = null;

function isConversationResponse(response) {
  try {
    if (response.request().method() !== "POST") return false;
    const pathname = new URL(response.url()).pathname;
    return pathname.endsWith("/f/conversation") || pathname.endsWith("/backend-api/conversation");
  } catch {
    return false;
  }
}

async function captureConversationResponse(response, state) {
  if (!isConversationResponse(response)) return;
  try {
    const parsed = parseConversationStream(await response.body());
    if (!parsed.text) return;
    state.result = parsed;
    state.generation += 1;
  } catch {
    // Network capture is an opportunistic compatibility path. The server's
    // native DOM completion path remains available when Playwright cannot read
    // the response body or the frontend returns an unknown frame shape.
  }
}

function virtualTextCandidates(state, pageState) {
  const candidates = {
    first() { return candidates; },
    async count() {
      return state.generation > pageState.submissionGeneration && state.result?.text ? 1 : 0;
    },
    async innerText() {
      return state.generation > pageState.submissionGeneration ? String(state.result?.text || "") : "";
    },
  };
  return candidates;
}

function virtualAssistantMessage(real, state, pageState) {
  if (!(state.generation > pageState.submissionGeneration && state.result?.text)) return real;
  return {
    locator() { return virtualTextCandidates(state, pageState); },
    async evaluate() { return String(state.result.text); },
  };
}

function assistantCollection(page, state, pageState) {
  const real = page.locator(LEGACY_ASSISTANT_SELECTOR);
  return {
    async count() {
      const count = await real.count();
      if (count > 0) return count;
      try {
        return new URL(page.url()).pathname.startsWith("/c/") ? 1 : 0;
      } catch {
        return 0;
      }
    },
    last() { return virtualAssistantMessage(real.last(), state, pageState); },
  };
}

function wrapSendLocator(locator, state, pageState) {
  return new Proxy(locator, {
    get(target, property) {
      if (property === "first") return () => wrapSendLocator(target.first(), state, pageState);
      if (property === "click") {
        return async (...args) => {
          pageState.submissionGeneration = state.generation;
          return target.click(...args);
        };
      }
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
}

function isLegacyAssistantWait(predicate) {
  try {
    return typeof predicate === "function" && predicate.toString().includes("data-message-author-role");
  } catch {
    return false;
  }
}

function wrapPage(page, state) {
  if (!page || pageWrappers.has(page)) return pageWrappers.get(page) || page;
  const pageState = { submissionGeneration: state.generation };
  const proxy = new Proxy(page, {
    get(target, property) {
      if (property === "locator") {
        return (selector, ...args) => {
          if (selector === LEGACY_ASSISTANT_SELECTOR) return assistantCollection(target, state, pageState);
          const locator = target.locator(selector, ...args);
          if (selector === LEGACY_SEND_SELECTOR) return wrapSendLocator(locator, state, pageState);
          return locator;
        };
      }
      if (property === "waitForFunction") {
        return async (predicate, argument, options = {}) => {
          if (!isLegacyAssistantWait(predicate)) return target.waitForFunction(predicate, argument, options);
          const timeout = Number.isFinite(options?.timeout) ? options.timeout : 120_000;
          const before = Number(argument) || 0;
          const deadline = Date.now() + Math.max(0, timeout);
          while (Date.now() <= deadline) {
            if (state.generation > pageState.submissionGeneration && state.result?.text) return;
            try {
              if (await target.locator(LEGACY_ASSISTANT_SELECTOR).count() > before) return;
            } catch {
              // A stale legacy DOM node does not invalidate the network path.
            }
            await new Promise((resolve) => setTimeout(resolve, 100));
          }
          throw new Error("ChatGPT generation produced neither network assistant text nor legacy assistant DOM");
        };
      }
      if (property === "context") return () => wrapContext(target.context());
      const value = Reflect.get(target, property, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  pageWrappers.set(page, proxy);
  return proxy;
}

export function wrapContext(context) {
  if (!context || contextWrappers.has(context)) return contextWrappers.get(context) || context;
  const state = { generation: 0, result: null };
  context.on("response", (response) => { void captureConversationResponse(response, state); });
  const proxy = new Proxy(context, {
    get(target, property) {
      if (property === "pages") return () => target.pages().map((page) => wrapPage(page, state));
      if (property === "newPage") return async (...args) => wrapPage(await target.newPage(...args), state);
      if (property === "on") {
        return (event, listener) => {
          if (event === "page") return target.on(event, (page) => listener(wrapPage(page, state)));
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
      if (property === "launchPersistentContext") return async (...args) => wrapContext(await target.launchPersistentContext(...args));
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

export function installAssistantNetworkRescueRequireHook() {
  if (hookInstalled) return () => {};
  hookInstalled = true;
  originalLoad = Module._load;
  Module._load = function assistantNetworkRescueLoad(request, parent, isMain) {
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
