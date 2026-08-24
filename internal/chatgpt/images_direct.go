package chatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

// assetPointerPattern matches the generated-media references the Web stream
// embeds in message content parts and metadata.
var assetPointerPattern = regexp.MustCompile(`^(?:sediment|file-service)://([A-Za-z0-9_-]{8,256})$`)

const maxGeneratedImageBytes = 64 << 20

// GenerateImage produces one image through the direct Web transport: the
// prompt is an ordinary conversation turn, the model routes it to the internal
// image tool, and the resulting asset pointer is downloaded through the
// file-service with the same account session. No browser is involved.
func (c *Client) GenerateImage(ctx context.Context, in ImageGenerationRequest) (ImageGenerationResult, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || len(prompt) > 32000 {
		return ImageGenerationResult{}, fmt.Errorf("prompt must contain 1 to 32000 characters")
	}
	if in.N != 0 && in.N != 1 {
		return ImageGenerationResult{}, fmt.Errorf("only n=1 is supported")
	}

	// Image generation is a regular-chat tool: temporary (history-disabled)
	// conversations do not offer it, so the turn must be persistent.
	historyKept := false
	request := Request{
		Model:           strings.TrimSpace(in.Model),
		Turns:           []Turn{{Role: "user", Text: prompt}},
		HistoryDisabled: &historyKept,
		Attachments:     in.Attachments,
	}
	var pointers []string
	var conversationID string
	var replyText strings.Builder
	err := c.Stream(ctx, request, func(event Event) error {
		if event.ConversationID != "" {
			conversationID = event.ConversationID
		}
		replyText.WriteString(event.Text)
		if len(event.AssetPointers) != 0 {
			pointers = event.AssetPointers
		}
		return nil
	})
	if err != nil {
		return ImageGenerationResult{}, err
	}

	pointer := newestAssetPointer(pointers)
	if pointer == "" {
		hint := strings.TrimSpace(replyText.String())
		if len(hint) > 300 {
			hint = hint[:300] + "…"
		}
		if hint != "" {
			return ImageGenerationResult{}, fmt.Errorf("official frontend answered without generating an image asset; assistant reply: %s", hint)
		}
		return ImageGenerationResult{}, fmt.Errorf("official frontend returned no generated image asset for this prompt")
	}
	data, mimeType, err := c.downloadGeneratedAsset(ctx, pointer, conversationID)
	if err != nil {
		return ImageGenerationResult{}, err
	}
	return ImageGenerationResult{
		Created: time.Now().Unix(),
		Images:  []GeneratedImage{{MIMEType: mimeType, DataBase64: base64.StdEncoding.EncodeToString(data)}},
	}, nil
}

// newestAssetPointer picks the last valid pointer; later pointers are the
// finished render while earlier ones are drafts.
func newestAssetPointer(pointers []string) string {
	for i := len(pointers) - 1; i >= 0; i-- {
		if assetPointerPattern.MatchString(strings.TrimSpace(pointers[i])) {
			return strings.TrimSpace(pointers[i])
		}
	}
	return ""
}

// downloadGeneratedAsset resolves one asset pointer to raw validated bytes.
func (c *Client) downloadGeneratedAsset(ctx context.Context, pointer, conversationID string) ([]byte, string, error) {
	match := assetPointerPattern.FindStringSubmatch(strings.TrimSpace(pointer))
	if match == nil {
		return nil, "", fmt.Errorf("generated asset pointer is not downloadable")
	}
	fileID := match[1]

	token, cookie, accountID, err := c.session(ctx)
	if err != nil {
		return nil, "", err
	}
	endpoint := fmt.Sprintf("%s/backend-api/files/download/%s?conversation_id=%s&inline=false",
		c.baseURL, fileID, conversationID)
	body, status, err := c.authenticatedGet(ctx, endpoint, token, cookie, accountID)
	if err != nil {
		return nil, "", fmt.Errorf("generated asset resolver failed: %w", err)
	}
	if status != http.StatusOK {
		preview := strings.TrimSpace(string(body))
		if len(preview) > 300 {
			preview = preview[:300] + "…"
		}
		return nil, "", &UpstreamError{
			StatusCode: status,
			Message:    fmt.Sprintf("generated asset download was rejected (conversation_id=%v preview=%q)", conversationID != "", preview),
		}
	}

	// The resolver answers either with the raw media or a JSON envelope that
	// points at a short-lived download URL hosted on the file CDN.
	var envelope struct {
		DownloadURL string `json:"download_url"`
		Status      string `json:"status"`
	}
	if json.Unmarshal(body, &envelope) == nil && strings.TrimSpace(envelope.DownloadURL) != "" {
		var payload []byte
		var fetchErr error
		if strings.HasPrefix(envelope.DownloadURL, c.baseURL+"/") {
			// Same-origin signed estuary URL: serve it with the account session.
			estuaryBody, estuaryStatus, estuaryErr := c.authenticatedGet(ctx, envelope.DownloadURL, token, cookie, accountID)
			switch {
			case estuaryErr != nil:
				fetchErr = estuaryErr
			case estuaryStatus == http.StatusOK && len(estuaryBody) <= maxGeneratedImageBytes && sniffImageMIME(estuaryBody) != "":
				payload = estuaryBody
			default:
				fetchErr = &UpstreamError{StatusCode: estuaryStatus, Message: "estuary asset endpoint returned no image"}
			}
		} else {
			payload, fetchErr = c.fetchCDNAsset(ctx, envelope.DownloadURL)
		}
		if payload == nil {
			if fetchErr == nil {
				fetchErr = fmt.Errorf("asset endpoint returned unusable content")
			}
			if os.Getenv("GPTWEB_DEBUG_WIRE") == "1" {
				log.Printf("asset fetch failed (%v); resolver body preview=%.200q", fetchErr, string(body))
			}
			// Retry through the inline resolver, which serves bytes from the
			// chatgpt.com origin instead of a protected host.
			inlineEndpoint := fmt.Sprintf("%s/backend-api/files/download/%s?conversation_id=%s&inline=true",
				c.baseURL, fileID, conversationID)
			inlineBody, inlineStatus, inlineErr := c.authenticatedGet(ctx, inlineEndpoint, token, cookie, accountID)
			if os.Getenv("GPTWEB_DEBUG_WIRE") == "1" {
				log.Printf("inline retry: status=%d err=%v head=%.60q", inlineStatus, inlineErr, string(inlineBody))
			}
			if inlineErr != nil || inlineStatus != http.StatusOK || sniffImageMIME(inlineBody) == "" {
				return nil, "", fmt.Errorf("generated asset fetch failed: %w", fetchErr)
			}
			payload = inlineBody
		}
		body = payload
	}

	mimeType := sniffImageMIME(body)
	if mimeType == "" {
		return nil, "", fmt.Errorf("downloaded generated asset did not match a supported image format")
	}
	return body, mimeType, nil
}

// fetchCDNAsset downloads one short-lived CDN URL with browser-consistent
// headers; the file host sits behind bot scoring that reacts to the request
// identity, not just the signed URL.
func (c *Client) fetchCDNAsset(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Referer", c.baseURL+"/")
	if ua := strings.TrimSpace(c.userAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("generated asset fetch failed: %w", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxGeneratedImageBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK || len(payload) > maxGeneratedImageBytes {
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Message: "generated asset download failed"}
	}
	return payload, nil
}

func (c *Client) authenticatedGet(ctx context.Context, url, token, cookie, accountID string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-ID", accountID)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if ua := strings.TrimSpace(c.userAgent); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxGeneratedImageBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return payload, resp.StatusCode, nil
}

func sniffImageMIME(data []byte) string {
	switch {
	case len(data) >= 8 && data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G':
		return "image/png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}
