import assert from "node:assert/strict";
import test from "node:test";
import { isTransientFrontendErrorText } from "./frontend-errors.mjs";

test("recognizes official temporary frontend failures", () => {
	assert.equal(isTransientFrontendErrorText("ChatGPT 暫時遇到問題。我們正在努力恢復服務。查看服務狀態"), true);
	assert.equal(isTransientFrontendErrorText("ChatGPT is temporarily unavailable. Please try again later."), true);
	assert.equal(isTransientFrontendErrorText("Something went wrong. Please reload the page."), true);
});

test("does not classify ordinary model text or oversized content", () => {
	assert.equal(isTransientFrontendErrorText("The phrase Something went wrong appears in the source."), false);
	assert.equal(isTransientFrontendErrorText("ChatGPT is available."), false);
	assert.equal(isTransientFrontendErrorText("Something went wrong " + "x".repeat(500)), false);
});
