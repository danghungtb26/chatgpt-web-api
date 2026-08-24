import "./handler-guard.mjs";

// The browser relay deliberately uses Playwright's native objects in
// production. The optional probe/rescue modules are retained as standalone
// diagnostics, but stacking module-loader proxies around Playwright changes
// page and locator semantics and can turn a successful browser turn into a
// false "no assistant response" failure.
await import("./server.mjs");
