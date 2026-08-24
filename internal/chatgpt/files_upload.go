package chatgpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	// Registers decoders for image.DecodeConfig pixel-dimension probing.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strings"
	"time"
)

// uploadedDocument is one attachment that has been registered and uploaded.
type uploadedDocument struct {
	fileID   string
	name     string
	size     int64
	mimeType string
}

const (
	documentProcessingTimeout      = 15 * time.Second
	documentProcessingPollInterval = 750 * time.Millisecond
)

type documentProcessingState uint8

const (
	documentProcessingPending documentProcessingState = iota
	documentProcessingReady
	documentProcessingFailed
)

// documentMIMEAllowed reports whether a MIME type can be carried by the direct
// document upload path. Images stay browser-only because the Web composer
// attaches them through a different multimodal flow.
func documentMIMEAllowed(mimeType string) bool {
	mimeType = strings.ToLower(strings.TrimSpace(mimeType))
	if mimeType == "" {
		return false
	}
	if strings.HasPrefix(mimeType, "text/") {
		return true
	}
	switch mimeType {
	case "application/json", "application/xml", "application/javascript",
		"application/x-yaml", "application/yaml", "application/toml",
		"application/csv", "application/markdown", "application/sql":
		return true
	}
	if strings.HasSuffix(mimeType, "+json") || strings.HasSuffix(mimeType, "+xml") {
		return true
	}
	return false
}

// prepareDocumentAttachments uploads every supported text document and returns
// their attachment references. Unsupported (image) attachments still require
// the embedded frontend transport, so they fail fast here.
func (c *Client) prepareDocumentAttachments(ctx context.Context, attachments []Attachment) ([]uploadedDocument, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	out := make([]uploadedDocument, 0, len(attachments))
	for _, attachment := range attachments {
		name := strings.TrimSpace(attachment.Name)
		if name == "" {
			name = "document.txt"
		}
		mimeType := attachment.MIMEType
		if mimeType == "" {
			mimeType = "text/plain"
		}
		if strings.HasPrefix(strings.ToLower(mimeType), "image/") {
			// Images ride the image_asset_pointer path, not document metadata.
			continue
		}

		encoded := strings.TrimSpace(attachment.DataBase64)
		fileID := strings.TrimSpace(attachment.FileID)
		size := attachment.SizeBytes
		if encoded != "" {
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, fmt.Errorf("decode attachment %q: %w", name, err)
			}
			if len(data) == 0 {
				return nil, fmt.Errorf("attachment %q contains no document bytes", name)
			}
			if attachment.SizeBytes != 0 && attachment.SizeBytes != int64(len(data)) {
				return nil, fmt.Errorf("attachment %q size metadata does not match its document bytes", name)
			}
			if !documentMIMEAllowed(mimeType) {
				return nil, fmt.Errorf("attachment %q with MIME type %q requires the embedded frontend transport; only text documents are supported directly", name, mimeType)
			}
			// A FileID alongside bytes may be a gateway-local ID. The direct Web
			// transport must upload those bytes and use the returned upstream ID;
			// only a byte-free reference is trusted as an existing Web file.
			fileID, err = c.UploadDocument(ctx, name, data)
			if err != nil {
				return nil, err
			}
			size = int64(len(data))
		} else {
			if fileID == "" {
				return nil, fmt.Errorf("attachment %q contains neither document bytes nor a Web file reference", name)
			}
			if size <= 0 {
				return nil, fmt.Errorf("attachment %q Web file reference requires a trusted non-zero size", name)
			}
			if size > 512<<20 {
				return nil, fmt.Errorf("attachment %q Web file reference exceeds the upstream upload ceiling", name)
			}
		}
		out = append(out, uploadedDocument{fileID: fileID, name: name, size: size, mimeType: mimeType})
	}
	return out, nil
}

// UploadDocument registers and uploads one text document through the Web
// file-service using the same account session as conversation turns. The
// returned file id can be referenced from a user message's attachment
// metadata. This is the browserless equivalent of attaching a file in the
// official composer.
func (c *Client) UploadDocument(ctx context.Context, name string, data []byte) (string, error) {
	return c.uploadFileRecord(ctx, name, "text/plain", data)
}

// uploadFileRecord registers and uploads arbitrary bytes under one MIME type.
func (c *Client) uploadFileRecord(ctx context.Context, name, mimeType string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("cannot upload an empty document")
	}
	if len(data) > 512<<20 {
		return "", fmt.Errorf("document exceeds the upstream upload ceiling")
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	}

	createBody, err := json.Marshal(map[string]any{
		"file_name": name,
		"file_size": len(data),
		"use_case":  "multimodal",
	})
	if err != nil {
		return "", err
	}

	token, cookie, accountID, err := c.session(ctx)
	if err != nil {
		return "", err
	}
	sessionID := newUUID()
	headers := c.webHeaders(c.deviceID, sessionID)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/backend-api/files", bytes.NewReader(createBody))
	if err != nil {
		return "", err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-ID", accountID)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("create file record: %w", err)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	_ = resp.Body.Close()
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", classifyUpstreamResponse(resp)
	}
	var created struct {
		FileID    string `json:"file_id"`
		ID        string `json:"id"`
		UploadURL string `json:"upload_url"`
	}
	_ = json.Unmarshal(payload, &created)
	fileID := strings.TrimSpace(created.FileID)
	if fileID == "" {
		fileID = strings.TrimSpace(created.ID)
	}
	if fileID == "" || strings.TrimSpace(created.UploadURL) == "" {
		return "", fmt.Errorf("file record response carried no upload target")
	}

	uploadReq, err := http.NewRequestWithContext(ctx, http.MethodPut, created.UploadURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	uploadReq.Header.Set("Content-Type", mimeType)
	uploadReq.Header.Set("x-ms-blob-type", "BlockBlob")
	uploadResp, err := c.http.Do(uploadReq)
	if err != nil {
		return "", fmt.Errorf("upload document bytes: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(uploadResp.Body, 4<<10))
	_ = uploadResp.Body.Close()
	if uploadResp.StatusCode < 200 || uploadResp.StatusCode >= 300 {
		return "", classifyUpstreamResponse(uploadResp)
	}

	doneReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/backend-api/files/"+fileID+"/uploaded", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", err
	}
	for key, value := range headers {
		doneReq.Header.Set(key, value)
	}
	doneReq.Header.Set("Authorization", "Bearer "+token)
	if accountID != "" {
		doneReq.Header.Set("ChatGPT-Account-ID", accountID)
	}
	if cookie != "" {
		doneReq.Header.Set("Cookie", cookie)
	}
	doneReq.Header.Set("Content-Type", "application/json")
	doneResp, err := c.http.Do(doneReq)
	if err != nil {
		return "", fmt.Errorf("finalize document upload: %w", err)
	}
	if doneResp.StatusCode < 200 || doneResp.StatusCode >= 300 {
		upstreamErr := classifyUpstreamResponse(doneResp)
		_ = doneResp.Body.Close()
		return "", upstreamErr
	}
	donePayload, err := io.ReadAll(io.LimitReader(doneResp.Body, 64<<10))
	_ = doneResp.Body.Close()
	if err != nil {
		return "", fmt.Errorf("read finalized document status: %w", err)
	}
	state, status, err := parseDocumentProcessingState(donePayload)
	if err != nil {
		return "", fmt.Errorf("finalize document upload: %w", err)
	}
	switch state {
	case documentProcessingReady:
		return fileID, nil
	case documentProcessingFailed:
		return "", fmt.Errorf("finalize document upload: document entered %q status", status)
	case documentProcessingPending:
		if err := c.waitForDocumentProcessing(ctx, token, cookie, accountID, fileID); err != nil {
			return "", err
		}
	}
	return fileID, nil
}

// waitForDocumentProcessing briefly polls the file record until it leaves the
// processing state so conversation turns never reference half-ingested files.
// maxDirectAttachments mirrors the official composer: at most ten files ride
// one conversation turn, counting documents and images together.
const maxDirectAttachments = 10

// uploadedImage is one image attachment registered with the file-service,
// carrying the pixel dimensions the wire's image_asset_pointer part requires.
type uploadedImage struct {
	fileID   string
	name     string
	size     int64
	width    int
	height   int
	mimeType string
}

// prepareImageAttachments uploads every image attachment and reads their
// pixel dimensions for the asset pointer parts.
func (c *Client) prepareImageAttachments(ctx context.Context, attachments []Attachment) ([]uploadedImage, error) {
	var out []uploadedImage
	for i, attachment := range attachments {
		mimeType := strings.ToLower(strings.TrimSpace(attachment.MIMEType))
		if !strings.HasPrefix(mimeType, "image/") {
			continue
		}
		name := strings.TrimSpace(attachment.Name)
		if name == "" {
			name = fmt.Sprintf("image-%d.png", i+1)
		}
		fileID := strings.TrimSpace(attachment.FileID)
		var size int64
		if encoded := strings.TrimSpace(attachment.DataBase64); encoded != "" {
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return nil, fmt.Errorf("decode image attachment %q: %w", name, err)
			}
			if len(data) == 0 {
				return nil, fmt.Errorf("image attachment %q contains no bytes", name)
			}
			fileID, err = c.uploadFileRecord(ctx, name, mimeType, data)
			if err != nil {
				return nil, err
			}
			size = int64(len(data))
			width, height := imageDimensions(data)
			out = append(out, uploadedImage{fileID: fileID, name: name, size: size, width: width, height: height, mimeType: mimeType})
			continue
		}
		if fileID == "" {
			return nil, fmt.Errorf("image attachment %q contains neither bytes nor a Web file reference", name)
		}
		if attachment.SizeBytes <= 0 {
			return nil, fmt.Errorf("image attachment %q Web file reference requires a positive size_bytes", name)
		}
		out = append(out, uploadedImage{fileID: fileID, name: name, size: attachment.SizeBytes, mimeType: mimeType})
	}
	return out, nil
}

// imageDimensions decodes pixel dimensions from supported image headers;
// unknown formats report zeros and the wire part omits them.
func imageDimensions(data []byte) (int, int) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return 0, 0
	}
	return config.Width, config.Height
}

func (c *Client) waitForDocumentProcessing(ctx context.Context, token, cookie, accountID, fileID string) error {
	deadline := time.Now().Add(documentProcessingTimeout)
	lastStatus := "processing"
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/backend-api/files/"+fileID, nil)
		if err != nil {
			return fmt.Errorf("poll document processing: %w", err)
		}
		for key, value := range c.webHeaders(c.deviceID, newUUID()) {
			req.Header.Set(key, value)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if accountID != "" {
			req.Header.Set("ChatGPT-Account-ID", accountID)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("poll document processing: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			upstreamErr := classifyUpstreamResponse(resp)
			_ = resp.Body.Close()
			return fmt.Errorf("poll document processing: %w", upstreamErr)
		}
		payload, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("poll document processing: read status: %w", readErr)
		}
		state, status, err := parseDocumentProcessingState(payload)
		if err != nil {
			return fmt.Errorf("poll document processing: %w", err)
		}
		lastStatus = status
		switch state {
		case documentProcessingReady:
			return nil
		case documentProcessingFailed:
			return fmt.Errorf("document processing entered %q status", status)
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		delay := documentProcessingPollInterval
		if remaining < delay {
			delay = remaining
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return fmt.Errorf("document processing did not become ready within %s (last status %q)", documentProcessingTimeout, lastStatus)
}

func parseDocumentProcessingState(payload []byte) (documentProcessingState, string, error) {
	var record struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(payload, &record); err != nil {
		return documentProcessingPending, "", fmt.Errorf("decode document status: %w", err)
	}
	status := strings.ToLower(strings.TrimSpace(record.Status))
	switch status {
	case "success", "processed", "ready", "complete", "completed":
		return documentProcessingReady, status, nil
	case "processing", "pending", "queued", "uploaded":
		return documentProcessingPending, status, nil
	case "failed", "failure", "error", "rejected":
		return documentProcessingFailed, status, nil
	case "":
		return documentProcessingPending, "", fmt.Errorf("document status response carried no status")
	default:
		return documentProcessingPending, status, fmt.Errorf("document status response carried unsupported status %q", status)
	}
}
