import fs from "node:fs";
import path from "node:path";

const DEFAULT_MAX_BYTES = 8 * 1_048_576;

function assertFilePath(filePath) {
	if (typeof filePath !== "string" || filePath.trim() === "") throw new TypeError("filePath must be a non-empty string.");
}

export function readDurableJSONState(filePath, { maxBytes = DEFAULT_MAX_BYTES } = {}) {
	assertFilePath(filePath);
	if (!Number.isSafeInteger(maxBytes) || maxBytes < 1) throw new TypeError("maxBytes must be a positive safe integer.");
	try {
		const info = fs.statSync(filePath);
		if (!info.isFile()) throw new Error("durable state path is not a file");
		if (info.size > maxBytes) throw new Error("durable state exceeds the configured size limit");
		const document = JSON.parse(fs.readFileSync(filePath, "utf8"));
		if (document == null || typeof document !== "object" || Array.isArray(document)) {
			throw new Error("durable state root must be an object");
		}
		return document;
	} catch (error) {
		if (error?.code === "ENOENT") return null;
		throw error;
	}
}

async function replaceFileAtomically(filePath, encoded) {
	const directory = path.dirname(filePath);
	await fs.promises.mkdir(directory, { recursive: true });
	const temporaryPath = path.join(directory, `.${path.basename(filePath)}.${process.pid}.${Date.now()}.tmp`);
	let handle;
	try {
		handle = await fs.promises.open(temporaryPath, "w", 0o600);
		await handle.writeFile(encoded, "utf8");
		await handle.sync();
		await handle.close();
		handle = undefined;
		let lastError;
		for (const delayMs of [0, 10, 50, 200]) {
			if (delayMs) await new Promise((resolve) => setTimeout(resolve, delayMs));
			try {
				await fs.promises.rename(temporaryPath, filePath);
				return;
			} catch (error) {
				lastError = error;
			}
		}
		throw lastError;
	} finally {
		if (handle) await handle.close().catch(() => {});
		await fs.promises.unlink(temporaryPath).catch(() => {});
	}
}

export class DebouncedDurableJSONState {
	#filePath;
	#delayMs;
	#maxBytes;
	#onError;
	#timer;
	#pendingDocument;
	#writeTail = Promise.resolve();

	constructor(filePath, {
		delayMs = 250,
		maxBytes = DEFAULT_MAX_BYTES,
		onError = () => {},
	} = {}) {
		assertFilePath(filePath);
		if (!Number.isSafeInteger(delayMs) || delayMs < 0 || delayMs > 60_000) throw new TypeError("delayMs must be between 0 and 60000.");
		if (!Number.isSafeInteger(maxBytes) || maxBytes < 1) throw new TypeError("maxBytes must be a positive safe integer.");
		if (typeof onError !== "function") throw new TypeError("onError must be a function.");
		this.#filePath = filePath;
		this.#delayMs = delayMs;
		this.#maxBytes = maxBytes;
		this.#onError = onError;
	}

	schedule(documentOrFactory) {
		if (typeof documentOrFactory !== "function"
			&& (documentOrFactory == null || typeof documentOrFactory !== "object" || Array.isArray(documentOrFactory))) {
			throw new TypeError("durable state must be an object or a factory returning one.");
		}
		this.#pendingDocument = documentOrFactory;
		if (this.#timer) return;
		this.#timer = setTimeout(() => {
			this.#timer = undefined;
			void this.flush().catch((error) => this.#onError(error));
		}, this.#delayMs);
		this.#timer.unref?.();
	}

	async flush() {
		if (this.#timer) {
			clearTimeout(this.#timer);
			this.#timer = undefined;
		}
		while (this.#pendingDocument != null) {
			const pending = this.#pendingDocument;
			this.#pendingDocument = null;
			const document = typeof pending === "function" ? pending() : pending;
			if (document == null || typeof document !== "object" || Array.isArray(document)) {
				throw new TypeError("durable state factory must return an object.");
			}
			const encoded = `${JSON.stringify(document)}\n`;
			if (Buffer.byteLength(encoded) > this.#maxBytes) throw new Error("durable state exceeds the configured size limit");
			this.#writeTail = this.#writeTail
				.catch(() => {})
				.then(() => replaceFileAtomically(this.#filePath, encoded));
			await this.#writeTail;
		}
	}
}
