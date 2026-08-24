function validConversationID(value) {
  return typeof value === "string" && /^[A-Za-z0-9_-]{8,128}$/.test(value) ? value : null;
}

function textFromContent(content) {
  if (typeof content === "string") return content;
  if (!content || typeof content !== "object") return "";
  if (Array.isArray(content.parts)) {
    const parts = content.parts.map((part) => {
      if (typeof part === "string") return part;
      if (part && typeof part === "object") {
        if (typeof part.text === "string") return part.text;
        if (typeof part.content === "string") return part.content;
      }
      return "";
    }).filter(Boolean);
    if (parts.length) return parts.join("");
  }
  if (typeof content.text === "string") return content.text;
  return "";
}

function assistantTextFromMessage(value) {
  if (!value || typeof value !== "object") return "";
  const role = value.author?.role ?? value.role;
  if (role !== "assistant") return "";
  const recipient = typeof value.recipient === "string" ? value.recipient.trim() : "";
  if (recipient && recipient !== "all") return "";
  if (value.metadata?.is_visually_hidden_from_conversation === true) return "";
  return textFromContent(value.content);
}

function noteToolName(state, value) {
  const name = canonicalToolName(value);
  if (name) state.toolsUsed.add(name);
}

function inspectToolUsage(value, state) {
  const author = value.author && typeof value.author === "object" ? value.author : null;
  const role = String(author?.role ?? value.role ?? "").trim().toLowerCase();
  if (role === "assistant") noteToolName(state, value.recipient);
  if (role === "tool") noteToolName(state, author?.name ?? value.name);

  const metadata = value.metadata && typeof value.metadata === "object" ? value.metadata : null;
  const messageSTE = metadata?.server_ste_metadata;
  if (messageSTE && typeof messageSTE === "object" && messageSTE.tool_invoked !== false) {
    noteToolName(state, messageSTE.tool_name);
  }
  if (metadata?.tool_name) noteToolName(state, metadata.tool_name);

  const eventType = String(value.type || value.event || "").trim().toLowerCase();
  if (eventType === "server_ste_metadata" && metadata?.tool_invoked !== false) {
    noteToolName(state, metadata?.tool_name);
  }
}

function inspectValue(value, state, depth = 0) {
  if (depth > 14 || value == null) return;
  if (Array.isArray(value)) {
    for (const item of value.slice(0, 200)) inspectValue(item, state, depth + 1);
    return;
  }
  if (typeof value !== "object") return;

  inspectToolUsage(value, state);

  const conversationID = validConversationID(value.conversation_id);
  if (conversationID) state.conversationID = conversationID;

  const direct = assistantTextFromMessage(value);
  if (direct) state.text = direct;
  const nestedMessage = assistantTextFromMessage(value.message);
  if (nestedMessage) state.text = nestedMessage;

  const eventType = String(value.type || value.event || "").toLowerCase();
  const assistantDelta = eventType.includes("delta")
    && !eventType.includes("tool")
    && (eventType === "delta" || eventType.includes("content") || eventType.includes("text") || eventType.includes("message"));
  if (assistantDelta && typeof value.delta === "string") state.delta += value.delta;
  if (assistantDelta && typeof value.text === "string") state.delta += value.text;

  for (const child of Object.values(value)) inspectValue(child, state, depth + 1);
}

function jsonFrames(buffer) {
  const source = Buffer.isBuffer(buffer) ? buffer.toString("utf8") : String(buffer || "");
  const frames = [];
  let dataLines = [];
  const flush = () => {
    if (!dataLines.length) return;
    const data = dataLines.join("\n").trim();
    dataLines = [];
    if (data && data !== "[DONE]") frames.push(data);
  };
  for (const rawLine of source.split(/\r?\n/)) {
    const line = rawLine.trimEnd();
    if (!line) {
      flush();
      continue;
    }
    if (line.startsWith("data:")) {
      dataLines.push(line.slice(5).trimStart());
      continue;
    }
    if (!dataLines.length && (line.trimStart().startsWith("{") || line.trimStart().startsWith("["))) frames.push(line.trim());
  }
  flush();
  return frames;
}

function normalizedConversationText(value, trim = false) {
  const text = String(value || "").replace(/\r\n?/g, "\n").replace(/[\u200B-\u200D\uFEFF]/g, "");
  return trim ? text.trim() : text;
}

/**
 * Incrementally decodes ChatGPT's SSE/NDJSON conversation response. A short
 * tail is retained until completion so a frontend patch can rewrite the most
 * recent rendered fragment without corrupting already emitted API deltas.
 */
export class ConversationStreamDecoder {
  #decoder = new StringDecoder("utf8");
  #lineBuffer = "";
  #dataLines = [];
  #state = { text: "", delta: "", conversationID: null, toolsUsed: new Set() };
  #emittedText = "";
  #holdback;
  #ended = false;
  #done = false;
  #rewriteDetected = false;

  constructor({ holdback = 64 } = {}) {
    if (!Number.isSafeInteger(holdback) || holdback < 0 || holdback > 4096) {
      throw new TypeError("holdback must be an integer between 0 and 4096");
    }
    this.#holdback = holdback;
  }

  push(chunk) {
    if (this.#ended) throw new Error("conversation stream is already complete");
    const buffer = Buffer.isBuffer(chunk) ? chunk : Buffer.from(String(chunk || ""));
    this.#consumeText(this.#decoder.write(buffer));
    return this.#drain(false);
  }

  finish(chunk = "") {
    if (this.#ended) return this.snapshot();
    if (chunk) this.push(chunk);
    this.#consumeText(this.#decoder.end());
    if (this.#lineBuffer) {
      this.#consumeLine(this.#lineBuffer.replace(/\r$/, ""));
      this.#lineBuffer = "";
    }
    this.#flushFrame();
    this.#ended = true;
    return this.#drain(true);
  }

  snapshot() {
    const text = normalizedConversationText(this.#state.text || this.#state.delta, this.#ended);
    return Object.freeze({
      delta: "",
      text,
      emitted_text: this.#emittedText,
      conversation_id: this.#state.conversationID,
      tools_used: canonicalToolsUsed(this.#state.toolsUsed),
      done: this.#done || this.#ended,
      rewrite_detected: this.#rewriteDetected,
    });
  }

  #consumeText(text) {
    this.#lineBuffer += text;
    for (;;) {
      const newline = this.#lineBuffer.indexOf("\n");
      if (newline < 0) return;
      const line = this.#lineBuffer.slice(0, newline).replace(/\r$/, "");
      this.#lineBuffer = this.#lineBuffer.slice(newline + 1);
      this.#consumeLine(line);
    }
  }

  #consumeLine(rawLine) {
    const line = rawLine.trimEnd();
    if (!line) {
      this.#flushFrame();
      return;
    }
    if (line.startsWith("data:")) {
      this.#dataLines.push(line.slice(5).trimStart());
      return;
    }
    if (!this.#dataLines.length && (line.trimStart().startsWith("{") || line.trimStart().startsWith("["))) {
      this.#consumeFrame(line.trim());
    }
  }

  #flushFrame() {
    if (!this.#dataLines.length) return;
    const frame = this.#dataLines.join("\n").trim();
    this.#dataLines = [];
    if (!frame) return;
    if (frame === "[DONE]") {
      this.#done = true;
      return;
    }
    this.#consumeFrame(frame);
  }

  #consumeFrame(frame) {
    try {
      const value = JSON.parse(frame);
      inspectValue(value, this.#state);
      const type = String(value?.type || value?.event || "").toLowerCase();
      if (type === "done" || type === "message_stream_complete") this.#done = true;
    } catch {
      // Ignore non-JSON event payloads and continue with later complete frames.
    }
  }

  #drain(final) {
    const candidate = normalizedConversationText(this.#state.text || this.#state.delta, final);
    if (!candidate.startsWith(this.#emittedText)) {
      this.#rewriteDetected = true;
      return Object.freeze({
        delta: "",
        text: candidate,
        emitted_text: this.#emittedText,
        conversation_id: this.#state.conversationID,
        tools_used: canonicalToolsUsed(this.#state.toolsUsed),
        done: this.#done || final,
        rewrite_detected: true,
      });
    }
    const emitThrough = final ? candidate.length : Math.max(0, candidate.length - this.#holdback);
    const delta = emitThrough > this.#emittedText.length
      ? candidate.slice(this.#emittedText.length, emitThrough)
      : "";
    this.#emittedText += delta;
    return Object.freeze({
      delta,
      text: candidate,
      emitted_text: this.#emittedText,
      conversation_id: this.#state.conversationID,
      tools_used: canonicalToolsUsed(this.#state.toolsUsed),
      done: this.#done || final,
      rewrite_detected: this.#rewriteDetected,
    });
  }
}

export function parseConversationStream(buffer) {
  const state = { text: "", delta: "", conversationID: null, toolsUsed: new Set() };
  for (const frame of jsonFrames(buffer)) {
    try {
      inspectValue(JSON.parse(frame), state);
    } catch {
      // Ignore non-JSON event payloads and keep scanning later frames.
    }
  }
  const text = normalizedConversationText(state.text || state.delta, true);
  return { text, conversation_id: state.conversationID, tools_used: canonicalToolsUsed(state.toolsUsed) };
}
import { StringDecoder } from "node:string_decoder";
import { canonicalToolName, canonicalToolsUsed } from "./tool-usage.mjs";
