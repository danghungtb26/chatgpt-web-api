(() => {
  if (location.hostname !== "chatgpt.com") {
    throw new Error("Run this observer only on https://chatgpt.com.");
  }

  if (window.__GPTWEB_PREPARE_SHAPE_OBSERVER__) {
    console.log("Prepare shape observer is already installed.");
    return;
  }

  const maxDepth = 6;
  const maxKeys = 100;
  const maxArraySamples = 3;

  function shape(value, depth = 0) {
    if (depth > maxDepth) return { type: "depth_limit" };
    if (value === null) return { type: "null" };

    const type = typeof value;
    if (type === "string") return { type: "string", length: value.length };
    if (type === "number") return { type: "number" };
    if (type === "boolean") return { type: "boolean" };
    if (type === "undefined") return { type: "undefined" };

    if (Array.isArray(value)) {
      return {
        type: "array",
        length: value.length,
        samples: value.slice(0, maxArraySamples).map((item) => shape(item, depth + 1)),
      };
    }

    if (type === "object") {
      const keys = Object.keys(value).sort().slice(0, maxKeys);
      const fields = {};
      for (const key of keys) fields[key] = shape(value[key], depth + 1);
      return {
        type: "object",
        key_count: Object.keys(value).length,
        fields,
      };
    }

    return { type };
  }

  function parseJSONText(text) {
    if (typeof text !== "string" || text.length === 0) return null;
    try {
      return JSON.parse(text);
    } catch {
      return null;
    }
  }

  function requestBodyShape(input, init) {
    const body = init?.body;
    if (typeof body === "string") {
      const parsed = parseJSONText(body);
      return parsed === null
        ? { type: "non_json_string", length: body.length }
        : shape(parsed);
    }

    if (body instanceof URLSearchParams) {
      return {
        type: "url_search_params",
        names: [...new Set([...body.keys()])].sort(),
      };
    }

    if (body instanceof FormData) {
      return {
        type: "form_data",
        names: [...new Set([...body.keys()])].sort(),
      };
    }

    if (body != null) return { type: Object.prototype.toString.call(body) };

    if (input instanceof Request) {
      return { type: "request_body_not_inspected" };
    }

    return { type: "none" };
  }

  function headerNames(input, init) {
    const names = new Set();
    try {
      if (input instanceof Request) {
        input.headers.forEach((_, name) => names.add(name.toLowerCase()));
      }
      new Headers(init?.headers || {}).forEach((_, name) => names.add(name.toLowerCase()));
    } catch {}
    return [...names].sort();
  }

  const observations = [];
  const originalFetch = window.fetch;

  window.fetch = async function observedFetch(input, init = {}) {
    const rawURL =
      typeof input === "string"
        ? input
        : input instanceof URL
          ? input.href
          : input?.url || "";

    const url = new URL(rawURL, location.href);
    const isPrepare =
      url.hostname === "chatgpt.com" &&
      url.pathname === "/backend-api/f/conversation/prepare";

    if (!isPrepare) return originalFetch.apply(this, arguments);

    const observation = {
      time: new Date().toISOString(),
      path: url.pathname,
      method: String(init.method || (input instanceof Request ? input.method : "POST")).toUpperCase(),
      request_header_names: headerNames(input, init),
      request_body_shape: requestBodyShape(input, init),
    };

    const started = performance.now();
    try {
      const response = await originalFetch.apply(this, arguments);
      observation.status = response.status;
      observation.duration_ms = Math.round(performance.now() - started);
      observation.response_header_names = [];
      response.headers.forEach((_, name) => observation.response_header_names.push(name.toLowerCase()));
      observation.response_header_names = [...new Set(observation.response_header_names)].sort();
      observation.content_type = response.headers.get("content-type") || null;

      try {
        const clone = response.clone();
        const text = await clone.text();
        const parsed = parseJSONText(text);
        observation.response_body_shape = parsed === null
          ? { type: "non_json_or_empty", length: text.length }
          : shape(parsed);
      } catch (error) {
        observation.response_body_shape = {
          type: "unavailable",
          error: String(error?.message || error).slice(0, 160),
        };
      }

      observations.push(observation);
      console.log("[GPTWeb prepare shape]", observation);
      return response;
    } catch (error) {
      observation.status = 0;
      observation.duration_ms = Math.round(performance.now() - started);
      observation.error = String(error?.message || error).slice(0, 160);
      observations.push(observation);
      console.log("[GPTWeb prepare shape]", observation);
      throw error;
    }
  };

  window.__GPTWEB_PREPARE_SHAPE_OBSERVER__ = true;
  window.__GPTWEB_PREPARE_SHAPES__ = observations;

  console.log("Prepare shape observer installed. Send one normal ChatGPT message, then run:");
  console.log("copy(JSON.stringify(window.__GPTWEB_PREPARE_SHAPES__, null, 2))");
})();
