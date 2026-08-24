import assert from "node:assert/strict";
import test from "node:test";
import { ConversationStreamDecoder, parseConversationStream } from "./conversation-stream.mjs";

test("parses legacy assistant snapshots and the conversation id", () => {
  const body = [
    'data: {"message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["hel"]}},"conversation_id":"conv_12345678"}',
    '',
    'data: {"message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":["hello world"]}},"conversation_id":"conv_12345678"}',
    '',
    'data: [DONE]',
  ].join("\n");
  assert.deepEqual(parseConversationStream(body), { text: "hello world", conversation_id: "conv_12345678", tools_used: [] });
});

test("ignores user and tool payloads while finding nested assistant messages", () => {
  const body = [
    'data: {"message":{"author":{"role":"user"},"content":{"parts":["secret prompt"]}}}',
    '',
    'data: {"type":"message","payload":{"message":{"author":{"role":"assistant"},"content":{"parts":[{"text":"network answer"}]}}},"conversation_id":"abcdEFGH_123"}',
  ].join("\n");
  assert.deepEqual(parseConversationStream(body), { text: "network answer", conversation_id: "abcdEFGH_123", tools_used: [] });
});

test("filters internal Python tool turns from v1 patch streams", () => {
  const frames = [
    {
      p: "",
      o: "add",
      v: {
        message: {
          author: { role: "assistant" },
          recipient: "python",
          content: { content_type: "code", text: "private Python source" },
          metadata: {},
        },
      },
    },
    {
      type: "server_ste_metadata",
      metadata: {
        tool_name: "PythonCaasCotTool",
        tool_invoked: true,
        arguments: { path: "/mnt/data/private.jsonl", code: "must not cross the relay" },
      },
    },
    {
      type: "server_ste_metadata",
      metadata: { tool_name: "../../unsafe-tool", tool_invoked: true },
    },
    {
      p: "",
      o: "add",
      v: {
        message: {
          author: { role: "tool", name: "python" },
          recipient: "all",
          content: { content_type: "execution_output", text: "private tool output" },
          metadata: {},
        },
      },
    },
    {
      p: "",
      o: "add",
      v: {
        message: {
          author: { role: "assistant" },
          recipient: "all",
          content: { content_type: "text", parts: ["visually hidden assistant text"] },
          metadata: { is_visually_hidden_from_conversation: true },
        },
      },
    },
    {
      p: "",
      o: "add",
      v: {
        message: {
          author: { role: "assistant" },
          recipient: "all",
          content: { content_type: "text", parts: ["visible final answer"] },
          metadata: {},
        },
        conversation_id: "conv_python_123",
      },
    },
  ];
  const frameText = frames.map((frame) => `event: delta\ndata: ${JSON.stringify(frame)}\n`).join("\n");
  const body = `${frameText}\ndata: [DONE]\n\n`;

  assert.deepEqual(parseConversationStream(body), {
    text: "visible final answer",
    conversation_id: "conv_python_123",
    tools_used: ["python"],
  });

  const decoder = new ConversationStreamDecoder({ holdback: 0 });
  for (const frame of frames.slice(0, -1)) {
    const event = decoder.push(`event: delta\ndata: ${JSON.stringify(frame)}\n\n`);
    assert.equal(event.text, "");
    assert.equal(event.delta, "");
    assert.deepEqual(event.tools_used, ["python"]);
  }
  const visible = decoder.push(`event: delta\ndata: ${JSON.stringify(frames.at(-1))}\n\n`);
  assert.equal(visible.text, "visible final answer");
  assert.equal(visible.delta, "visible final answer");
  assert.deepEqual(visible.tools_used, ["python"]);
  assert.equal(visible.rewrite_detected, false);
  const done = decoder.finish("data: [DONE]\n\n");
  assert.equal(done.text, "visible final answer");
  assert.equal(done.emitted_text, "visible final answer");
  assert.deepEqual(done.tools_used, ["python"]);
  assert.equal(done.rewrite_detected, false);
  assert.equal(done.done, true);
});

test("supports delta-only streams without inventing non-assistant object text", () => {
  const body = [
    'data: {"type":"content.delta","delta":"hello "}',
    '',
    'data: {"type":"content.delta","delta":"again"}',
    '',
    'data: {"type":"tool.delta","delta":"tool output must not leak"}',
    '',
    'data: {"type":"metadata","text":"must not leak"}',
  ].join("\n");
  assert.deepEqual(parseConversationStream(body), { text: "hello again", conversation_id: null, tools_used: [] });
});

test("supports raw newline-delimited JSON fallback", () => {
  const body = '{"conversation_id":"12345678-abcd"}\n{"author":{"role":"assistant"},"content":{"text":"raw answer"}}\n';
  assert.deepEqual(parseConversationStream(body), { text: "raw answer", conversation_id: "12345678-abcd", tools_used: [] });
});

test("incrementally emits append-only text while retaining a rewrite tail", () => {
  const decoder = new ConversationStreamDecoder({ holdback: 4 });
  let event = decoder.push(Buffer.from('data: {"message":{"author":{"role":"assistant"},"content":{"parts":["hello wor'));
  assert.equal(event.delta, "");
  event = decoder.push(Buffer.from('ld"]}},"conversation_id":"conv_12345678"}\n\n'));
  assert.equal(event.delta, "hello w");
  assert.equal(event.conversation_id, "conv_12345678");
  event = decoder.push(Buffer.from('data: {"message":{"author":{"role":"assistant"},"content":{"parts":["hello world again"]}}}\n\n'));
  assert.equal(event.delta, "orld a");
  event = decoder.finish('data: [DONE]\n\n');
  assert.equal(event.delta, "gain");
  assert.equal(event.text, "hello world again");
  assert.equal(event.emitted_text, "hello world again");
  assert.equal(event.done, true);
});

test("incremental decoder preserves split utf8 and stops after a prefix rewrite", () => {
  const decoder = new ConversationStreamDecoder({ holdback: 1 });
  const frame = Buffer.from('data: {"type":"content.delta","delta":"你好"}\n\n');
  const split = frame.indexOf(Buffer.from("好"));
  assert.equal(decoder.push(frame.subarray(0, split + 1)).delta, "");
  let event = decoder.push(frame.subarray(split + 1));
  assert.equal(event.delta, "你");
  event = decoder.push('data: {"message":{"author":{"role":"assistant"},"content":{"parts":["改寫"]}}}\n\n');
  assert.equal(event.delta, "");
  assert.equal(event.rewrite_detected, true);
});
