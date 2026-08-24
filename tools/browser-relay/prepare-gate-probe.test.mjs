import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { PrepareGateRecorder, classifyPrepareRequest } from "./prepare-gate-probe.mjs";

test("classifies prepare proxy target without retaining header values", () => {
  const result = classifyPrepareRequest(
    "https://chatgpt.com/conversation/prepare?secret=query",
    "POST",
    {
      "x-openai-target-path": "/backend-api/f/conversation/prepare",
      "x-openai-target-route": "/backend-api/f/conversation/prepare",
      authorization: "Bearer secret-token",
      "oai-session-id": "secret-session",
      "oai-device-id": "secret-device",
      "x-oai-turn-trace-id": "secret-trace",
      "x-conduit-token": "no-token",
    },
  );
  assert.deepEqual(result, {
    namespace: "root",
    variant: "singular",
    target_path_class: "backend_api_f_prepare",
    target_route_class: "backend_api_f_prepare",
    authorization_present: true,
    session_present: true,
    device_present: true,
    turn_trace_present: true,
    conduit_header_class: "no_token",
  });
  assert.equal(JSON.stringify(result).includes("secret"), false);
});

test("records only structural prepare response facts", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "prepare-gate-test-"));
  const output = path.join(root, "diag.json");
  const recorder = new PrepareGateRecorder(output);
  const request = {
    url: () => "https://chatgpt.com/conversation/prepare",
    method: () => "POST",
    allHeaders: async () => ({ "x-openai-target-path": "/backend-api/f/conversation/prepare" }),
    response: async () => response,
    failure: () => null,
  };
  const response = {
    request: () => request,
    status: () => 200,
    allHeaders: async () => ({ "content-type": "application/json" }),
    body: async () => Buffer.from('{"status":"ok","conduit_token":"secret.jwt"}'),
  };
  await recorder.noteRequest(request);
  await recorder.noteResponse(response);
  await recorder.noteFinished(request);
  const text = fs.readFileSync(output, "utf8");
  const parsed = JSON.parse(text);
  assert.equal(parsed.prepare_requests_total, 1);
  assert.equal(parsed.prepare_events[0].response_status, 200);
  assert.equal(parsed.prepare_events[0].conduit_token_present, true);
  assert.equal(parsed.prepare_events[0].status_ok_present, true);
  assert.equal(text.includes("secret"), false);
  fs.rmSync(root, { recursive: true, force: true });
});
