export const MAX_ATTACHMENT_COUNT = 10;
export const MAX_ATTACHMENT_BYTES = 25 * 1_048_576;

const attachmentMIMETypes = new Set([
	"image/png",
	"image/jpeg",
	"image/gif",
	"image/webp",
	"text/plain",
	"text/markdown",
	"text/csv",
	"application/json",
	"application/pdf",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation",
]);

const fileIDPattern = /^[A-Za-z0-9_-]{8,256}$/u;
const base64Pattern = /^[A-Za-z0-9+/]*={0,2}$/u;

function attachmentName(attachment, index, required) {
	const supplied = attachment?.name;
	const name = required ? (typeof supplied === "string" ? supplied : "") : String(supplied || `image-${index + 1}.png`);
	if (!name || name.length > 255 || /[\\/\0]/u.test(name)) throw new Error("invalid attachment name");
	return name;
}

function attachmentMIMEType(attachment) {
	const mimeType = String(attachment?.mime_type || "");
	if (!attachmentMIMETypes.has(mimeType)) throw new Error("unsupported attachment MIME type");
	return mimeType;
}

function attachmentFileID(attachment) {
	const fileID = attachment?.file_id;
	if (typeof fileID !== "string" || !fileIDPattern.test(fileID)) throw new Error("invalid attachment file_id");
	return fileID;
}

function attachmentReferenceSize(attachment) {
	const size = attachment?.size_bytes;
	if (!Number.isSafeInteger(size) || size < 1 || size > MAX_ATTACHMENT_BYTES) throw new Error("invalid attachment size_bytes");
	return size;
}

function attachmentBuffer(attachment) {
	const encoded = String(attachment?.data_base64 || "");
	if (!encoded || !base64Pattern.test(encoded) || encoded.length % 4 !== 0) throw new Error("invalid attachment base64");
	const buffer = Buffer.from(encoded, "base64");
	if (!buffer.length || buffer.length > MAX_ATTACHMENT_BYTES) throw new Error("invalid attachment size");
	return buffer;
}

function hasAttachmentData(attachment) {
	return String(attachment?.data_base64 || "") !== "";
}

export function parseChatAttachments(input) {
	const attachments = Array.isArray(input?.attachments) ? input.attachments : [];
	if (attachments.length > MAX_ATTACHMENT_COUNT) throw new Error(`at most ${MAX_ATTACHMENT_COUNT} attachments are supported`);

	const imageFiles = [];
	const documents = [];
	for (let index = 0; index < attachments.length; index++) {
		const attachment = attachments[index];
		const mimeType = attachmentMIMEType(attachment);
		if (hasAttachmentData(attachment)) {
			const file = {
				name: attachmentName(attachment, index, false),
				mimeType,
				buffer: attachmentBuffer(attachment),
			};
			if (mimeType.startsWith("image/")) imageFiles.push(file);
			else documents.push({ kind: "data", file });
			continue;
		}

		const fileID = attachmentFileID(attachment);
		if (mimeType.startsWith("image/")) throw new Error("unsupported attachment file_id for image MIME type");
		documents.push({
			kind: "reference",
			upload: {
				id: fileID,
				name: attachmentName(attachment, index, true),
				size: attachmentReferenceSize(attachment),
				mimeType,
			},
		});
	}

	return { count: attachments.length, imageFiles, documents };
}

export function documentFilesToUpload(documents) {
	if (!Array.isArray(documents)) throw new Error("invalid parsed document attachments");
	return documents.flatMap((document) => {
		if (document?.kind === "reference") return [];
		if (document?.kind === "data") return [document.file];
		throw new Error("invalid parsed document attachment");
	});
}

export function materializeDocumentUploads(documents, uploadedDocuments) {
	if (!Array.isArray(documents) || !Array.isArray(uploadedDocuments)) throw new Error("invalid document upload result");
	const expectedUploads = documents.filter((document) => document?.kind === "data").length;
	if (uploadedDocuments.length !== expectedUploads) throw new Error("document upload result count mismatch");

	let uploadedIndex = 0;
	return documents.map((document) => {
		if (document?.kind === "reference") return document.upload;
		if (document?.kind === "data") return uploadedDocuments[uploadedIndex++];
		throw new Error("invalid parsed document attachment");
	});
}
