import assert from "node:assert/strict";
import test from "node:test";
import {
	documentFilesToUpload,
	materializeDocumentUploads,
	MAX_ATTACHMENT_BYTES,
	parseChatAttachments,
} from "./chat-attachments.mjs";

const validFileID = "file-0123456789abcdef";

function attachment(overrides = {}) {
	return {
		name: "context.txt",
		mime_type: "text/plain",
		data_base64: Buffer.from("context").toString("base64"),
		...overrides,
	};
}

test("data-backed images retain the composer upload shape", () => {
	const parsed = parseChatAttachments({
		attachments: [{ mime_type: "image/png", data_base64: "AA==" }],
	});
	assert.equal(parsed.count, 1);
	assert.deepEqual(parsed.documents, []);
	assert.equal(parsed.imageFiles.length, 1);
	assert.equal(parsed.imageFiles[0].name, "image-1.png");
	assert.equal(parsed.imageFiles[0].mimeType, "image/png");
	assert.deepEqual(parsed.imageFiles[0].buffer, Buffer.from([0]));
});

test("data-backed documents are separated from existing document references", () => {
	const parsed = parseChatAttachments({
		attachments: [
			attachment({ name: "first.txt" }),
			attachment({
				name: "already-uploaded.md",
				mime_type: "text/markdown",
				data_base64: "",
				file_id: validFileID,
				size_bytes: 1234,
			}),
		],
	});
	assert.equal(parsed.imageFiles.length, 0);
	assert.equal(parsed.documents.length, 2);
	assert.equal(parsed.documents[0].kind, "data");
	assert.deepEqual(parsed.documents[0].file.buffer, Buffer.from("context"));
	assert.deepEqual(parsed.documents[1], {
		kind: "reference",
		upload: {
			id: validFileID,
			name: "already-uploaded.md",
			size: 1234,
			mimeType: "text/markdown",
		},
	});
});

test("existing references enter uploads directly while data documents use upload results", () => {
	const firstReference = {
		kind: "reference",
		upload: { id: "file-reference-1", name: "first.txt", size: 10, mimeType: "text/plain" },
	};
	const dataDocument = { kind: "data", file: { name: "second.txt", mimeType: "text/plain", buffer: Buffer.from("second") } };
	const lastReference = {
		kind: "reference",
		upload: { id: "file-reference-2", name: "third.txt", size: 30, mimeType: "text/plain" },
	};
	const newlyUploaded = { id: "file-uploaded", name: "second.txt", size: 6, mimeType: "text/plain" };
	assert.deepEqual(documentFilesToUpload([firstReference, dataDocument, lastReference]), [dataDocument.file]);
	assert.deepEqual(
		materializeDocumentUploads([firstReference, dataDocument, lastReference], [newlyUploaded]),
		[firstReference.upload, newlyUploaded, lastReference.upload],
	);
});

test("document references require a strict file id", () => {
	for (const fileID of [undefined, "", "short", " file-01234567", "file/01234567", "file.01234567", 12345678]) {
		assert.throws(() => parseChatAttachments({
			attachments: [attachment({ data_base64: "", file_id: fileID, size_bytes: 1 })],
		}), /invalid attachment file_id/u, String(fileID));
	}
	assert.doesNotThrow(() => parseChatAttachments({
		attachments: [attachment({ data_base64: "", file_id: "12345678", size_bytes: 1 })],
	}));
});

test("document reference sizes are safe integers from one byte through 25 MiB", () => {
	for (const size of [undefined, "1", 0, -1, 1.5, MAX_ATTACHMENT_BYTES + 1, Number.MAX_SAFE_INTEGER + 1]) {
		assert.throws(() => parseChatAttachments({
			attachments: [attachment({ data_base64: "", file_id: validFileID, size_bytes: size })],
		}), /invalid attachment size_bytes/u, String(size));
	}
	for (const size of [1, MAX_ATTACHMENT_BYTES]) {
		const parsed = parseChatAttachments({
			attachments: [attachment({ data_base64: "", file_id: validFileID, size_bytes: size })],
		});
		assert.equal(parsed.documents[0].upload.size, size);
	}
});

test("file references are limited to named non-image documents", () => {
	assert.throws(() => parseChatAttachments({
		attachments: [attachment({ name: "", data_base64: "", file_id: validFileID, size_bytes: 1 })],
	}), /invalid attachment name/u);
	assert.throws(() => parseChatAttachments({
		attachments: [attachment({
			name: "image.png",
			mime_type: "image/png",
			data_base64: "",
			file_id: validFileID,
			size_bytes: 1,
		})],
	}), /unsupported attachment file_id for image MIME type/u);
});

test("data-backed attachments keep base64 and decoded-size validation", () => {
	for (const dataBase64 of ["", "not base64", "AAA", "===="]) {
		assert.throws(() => parseChatAttachments({
			attachments: [attachment({ data_base64: dataBase64 })],
		}), /invalid attachment (?:file_id|base64)/u, dataBase64);
	}
	assert.throws(() => parseChatAttachments({
		attachments: Array.from({ length: 11 }, () => attachment()),
	}), /at most 10 attachments are supported/u);
});

test("materialization rejects missing or surplus document upload results", () => {
	const documents = [{ kind: "data", file: { name: "context.txt" } }];
	assert.throws(() => materializeDocumentUploads(documents, []), /document upload result count mismatch/u);
	assert.throws(() => materializeDocumentUploads([], [{}]), /document upload result count mismatch/u);
});
