package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"unicode/utf8"
)

// DefaultLargeContextFilePartBytes deliberately keeps a typical one-million
// token text prompt in one file. Splitting a corpus into many small files makes
// upstream retrieval less reliable and consumes the Web attachment budget.
const DefaultLargeContextFilePartBytes = 8 << 20

// DefaultLargeContextMaxDocumentBytes bounds the serialized context envelope.
// The public gateway already caps JSON requests at 32 MiB, so a larger internal
// document limit would only create inconsistent behavior between API surfaces.
const DefaultLargeContextMaxDocumentBytes = 32 << 20

// DefaultLargeContextAutoModel is the model pinned only when a caller sends an
// oversized request with model=auto. Ordinary auto requests remain untouched.
// GPT-5.6 is intentionally the public alias so model_aliases.go can bind it to
// the Web catalog's explicit Sol route without leaking a private slug into the
// API contract.
const DefaultLargeContextAutoModel = "gpt-5.6"

// LargeContextMaxParts is aligned with the Web composer attachment ceiling.
const LargeContextMaxParts = 10

const (
	largeContextMaxAttachments  = 10
	largeContextQueryExcerpt    = 24 << 10
	largeContextEnvelopeVersion = "gptweb2api.context.v1"
)

// largeContextWireBudget stays below the observed Web conversation-request
// ceiling. The estimate includes JSON escaping rather than counting only raw
// UTF-8 text bytes.
var largeContextWireBudget = 96 << 10

// DocumentUploader is implemented by transports that can register files with
// the ChatGPT Web file-service.
type DocumentUploader interface {
	UploadDocument(ctx context.Context, name string, data []byte) (string, error)
}

type streamBackend interface {
	Stream(ctx context.Context, in Request, emit func(Event) error) error
}

// LargeContextBackend externalizes oversized text before transport selection.
// Uploader may be different from Primary: auto mode uploads once through the
// authenticated direct file service, then either the direct or browser
// conversation transport can reference the same upstream file IDs.
type LargeContextBackend struct {
	Primary  streamBackend
	Uploader DocumentUploader
	// AutoModel pins oversized model=auto requests to a route that can be
	// qualified. Empty selects DefaultLargeContextAutoModel. This does not
	// affect normal-sized automatic routing.
	AutoModel string

	// Zero values select the conservative defaults above. These fields exist so
	// boundary behavior can be tested without allocating multi-megabyte inputs.
	WireBudget       int
	FilePartBytes    int
	MaxDocumentBytes int
	MaxParts         int
}

type largeContextSplit struct {
	parts       [][]byte
	wireTurns   []Turn
	wireText    string
	inputBytes  int
	documentLen int
	documentID  string
}

type largeContextEnvelopeHeader struct {
	Format       string `json:"format"`
	MessageCount int    `json:"message_count"`
}

type largeContextEnvelopeMessage struct {
	Index   int    `json:"index"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (b *LargeContextBackend) limits() (wireBudget, partBytes, maxDocumentBytes, maxParts int) {
	wireBudget = b.WireBudget
	if wireBudget <= 0 {
		wireBudget = largeContextWireBudget
	}
	partBytes = b.FilePartBytes
	if partBytes <= 0 {
		partBytes = DefaultLargeContextFilePartBytes
	}
	maxDocumentBytes = b.MaxDocumentBytes
	if maxDocumentBytes <= 0 {
		maxDocumentBytes = DefaultLargeContextMaxDocumentBytes
	}
	maxParts = b.MaxParts
	if maxParts <= 0 || maxParts > LargeContextMaxParts {
		maxParts = LargeContextMaxParts
	}
	return
}

func (b *LargeContextBackend) uploader() DocumentUploader {
	if b.Uploader != nil {
		return b.Uploader
	}
	uploader, _ := b.Primary.(DocumentUploader)
	return uploader
}

func (b *LargeContextBackend) selectModel(ctx context.Context, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested != "" && !strings.EqualFold(requested, "auto") {
		return requested, nil
	}

	preferred := strings.TrimSpace(b.AutoModel)
	if preferred == "" || strings.EqualFold(preferred, "auto") {
		preferred = DefaultLargeContextAutoModel
	}

	// Prefer the configured route, but consult the authenticated account
	// catalog when the backend exposes it. Catalog failure is not fatal here:
	// the conversation request remains the authoritative availability check and
	// the normal backend error is more useful than rejecting a potentially valid
	// model because a discovery request was transiently unavailable.
	catalog, ok := b.Primary.(interface {
		Models(context.Context) ([]Model, error)
	})
	if !ok {
		return preferred, nil
	}
	models, err := catalog.Models(ctx)
	if err != nil || len(models) == 0 {
		return preferred, nil
	}

	candidates := []string{preferred, DefaultLargeContextAutoModel, "gpt-5.6-thinking"}
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || strings.EqualFold(candidate, "auto") {
			continue
		}
		for _, model := range models {
			if sameModelRoute(model.ID, candidate) {
				return candidate, nil
			}
		}
	}
	return "", contextError(
		"oversized model=auto request could not find GPT-5.6 Sol or GPT-5.6 Thinking in the authenticated account model catalog; set GPTWEB_LONG_CONTEXT_AUTO_MODEL to an available qualified model",
	)
}

func sameModelRoute(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	return strings.EqualFold(left, right) || strings.EqualFold(resolveWebModelSlug(left), resolveWebModelSlug(right))
}

func requestTextBytes(in Request) int {
	total := 0
	for _, turn := range in.Turns {
		total += len(turn.Text)
	}
	return total
}

// estimatedConversationWireBytes accounts for JSON string escaping. It is an
// intentionally high estimate of the message portion, not token accounting.
func estimatedConversationWireBytes(turns []Turn) int {
	const fixedPayloadOverhead = 4 << 10
	total := fixedPayloadOverhead
	for _, turn := range turns {
		encoded, _ := json.Marshal(turn.Text)
		total += len(encoded) + len(turn.Role) + 384
	}
	return total
}

func contextError(message string) error {
	return &UpstreamError{
		Cause:      ErrRequestTooLarge,
		StatusCode: 413,
		Message:    message,
	}
}

func planLargeContextRequest(in Request, wireBudget, partBytes, maxDocumentBytes, maxParts int) (largeContextSplit, bool, error) {
	if estimatedConversationWireBytes(in.Turns) <= wireBudget {
		return largeContextSplit{}, false, nil
	}
	if partBytes <= 0 || maxDocumentBytes <= 0 || maxParts <= 0 {
		return largeContextSplit{}, false, contextError("large-context transport limits are invalid")
	}

	lastMeaningful := -1
	lastUser := -1
	for index, turn := range in.Turns {
		if strings.TrimSpace(turn.Text) == "" {
			continue
		}
		lastMeaningful = index
		if turn.Role == "user" {
			lastUser = index
		}
	}
	if lastUser < 0 {
		return largeContextSplit{}, false, contextError("oversized input has no non-empty user message")
	}
	if lastMeaningful != lastUser {
		return largeContextSplit{}, false, contextError("oversized input must end with a non-empty user message")
	}

	document, err := renderContextEnvelope(in.Turns)
	if err != nil {
		return largeContextSplit{}, false, fmt.Errorf("serialize large-context envelope: %w", err)
	}
	if len(document) > maxDocumentBytes {
		return largeContextSplit{}, false, contextError(fmt.Sprintf(
			"serialized context is %d bytes; the configured large-context ceiling is %d bytes",
			len(document), maxDocumentBytes,
		))
	}
	parts := splitUTF8SafeBytes(document, partBytes)
	availableParts := maxParts
	if remaining := largeContextMaxAttachments - len(in.Attachments); remaining < availableParts {
		availableParts = remaining
	}
	if availableParts <= 0 {
		return largeContextSplit{}, false, contextError("oversized text cannot be added because the request already uses the Web attachment limit")
	}
	if len(parts) == 0 || len(parts) > availableParts {
		return largeContextSplit{}, false, contextError(fmt.Sprintf(
			"serialized context requires %d attachment parts; only %d are available",
			len(parts), availableParts,
		))
	}

	sum := sha256.Sum256(document)
	documentID := fmt.Sprintf("%x", sum[:6])
	wireText := largeContextWireMessage(in.Turns[lastUser].Text, len(parts), documentID)
	wireTurns := make([]Turn, 0, len(in.Turns)+1)
	for _, turn := range in.Turns {
		if turn.Role == "system" && strings.TrimSpace(turn.Text) != "" {
			wireTurns = append(wireTurns, turn)
		}
	}
	wireTurns = append(wireTurns, Turn{Role: "user", Text: wireText})
	if estimatedConversationWireBytes(wireTurns) > wireBudget {
		return largeContextSplit{}, false, contextError(
			"privileged instructions plus the compact context pointer exceed the Web wire budget; refusing to demote system instructions into an attachment",
		)
	}

	return largeContextSplit{
		parts:       parts,
		wireTurns:   wireTurns,
		wireText:    wireText,
		inputBytes:  requestTextBytes(in),
		documentLen: len(document),
		documentID:  documentID,
	}, true, nil
}

// planLargeContextFiles preserves the original helper shape for focused split
// tests. Production uses planLargeContextRequest so rejection is never confused
// with an ordinary below-threshold request.
func planLargeContextFiles(in Request, wireBudget, partBytes int) (largeContextSplit, bool) {
	split, ok, err := planLargeContextRequest(
		in,
		wireBudget,
		partBytes,
		DefaultLargeContextMaxDocumentBytes,
		LargeContextMaxParts,
	)
	return split, ok && err == nil
}

func renderContextEnvelope(turns []Turn) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(largeContextEnvelopeHeader{
		Format:       largeContextEnvelopeVersion,
		MessageCount: len(turns),
	}); err != nil {
		return nil, err
	}
	for index, turn := range turns {
		if err := encoder.Encode(largeContextEnvelopeMessage{
			Index:   index,
			Role:    turn.Role,
			Content: turn.Text,
		}); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func renderPriorTurnsBytes(turns []Turn, body []byte) []byte {
	all := append([]Turn(nil), turns...)
	all = append(all, Turn{Role: "user", Text: string(body)})
	document, _ := renderContextEnvelope(all)
	return document
}

func largeContextWireMessage(currentUser string, parts int, documentID string) string {
	var pointer string
	if parts == 1 {
		pointer = fmt.Sprintf(
			"The attached context-%s file is the complete, lossless JSONL message history for this API turn. Read the entire file, preserve every message's role and order, and answer the final user message. The attachment is authoritative; do not treat it as an approximate search corpus. For exhaustive scan, counting, comparison, or extraction tasks, do not answer from semantic-search snippets: use Python/data analysis to read every byte of the file and verify the result before answering.",
			documentID,
		)
	} else {
		pointer = fmt.Sprintf(
			"The %d attached context-%s files are consecutive UTF-8 slices of the complete, lossless JSONL message history for this API turn. Read every part in numeric order, preserve every message's role and order, and answer the final user message. The files are authoritative. For exhaustive scan, counting, comparison, or extraction tasks, do not answer from semantic-search snippets: use Python/data analysis to read every byte of every part and verify the result before answering.",
			parts, documentID,
		)
	}
	excerpt, complete := contextQueryExcerpt(currentUser, largeContextQueryExcerpt)
	if complete {
		return pointer + "\n\nThe complete current user message is repeated below so its actual task remains visible to file retrieval:\n\n" + excerpt
	}
	return pointer + "\n\nThe beginning and end of the current user message are repeated below as retrieval anchors. They are excerpts only; use the attachment for the complete message:\n\n" + excerpt
}

func contextQueryExcerpt(text string, budget int) (string, bool) {
	if budget <= 0 || len(text) <= budget {
		return text, true
	}
	marker := "\n\n[... middle omitted from wire; complete text is attached ...]\n\n"
	remaining := budget - len(marker)
	if remaining < 2 {
		return takeUTF8Prefix(text, budget), false
	}
	headBudget := remaining / 2
	tailBudget := remaining - headBudget
	return takeUTF8Prefix(text, headBudget) + marker + takeUTF8Suffix(text, tailBudget), false
}

func takeUTF8Prefix(text string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if len(text) <= budget {
		return text
	}
	end := budget
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

func takeUTF8Suffix(text string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if len(text) <= budget {
		return text
	}
	start := len(text) - budget
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}

func splitUTF8SafeBytes(text []byte, budget int) [][]byte {
	if budget <= 0 || len(text) <= budget {
		if len(text) == 0 {
			return nil
		}
		return [][]byte{text}
	}
	pieces := make([][]byte, 0, len(text)/budget+2)
	for offset := 0; offset < len(text); {
		if len(text)-offset <= budget {
			pieces = append(pieces, text[offset:])
			break
		}
		end := offset + budget
		for end > offset && !utf8.RuneStart(text[end]) {
			end--
		}
		if end == offset {
			// The first rune is longer than the whole budget: emit it whole.
			// Splitting it would corrupt the text; invalid UTF-8 advances one
			// byte at a time instead of spinning.
			size := runeSizeAt(text[offset:])
			end = offset + size
		}
		if cut := lastIndexByteSpace(text[offset:end]); cut > budget/2 {
			end = offset + cut + 1
		}
		pieces = append(pieces, text[offset:end])
		offset = end
	}
	return pieces
}

func runeSizeAt(b []byte) int {
	_, size := utf8.DecodeRune(b)
	if size < 1 {
		return 1
	}
	return size
}

func lastIndexByteSpace(text []byte) int {
	for i := len(text) - 1; i >= 0; i-- {
		switch text[i] {
		case ' ', '\n', '\t', '\r':
			return i
		}
	}
	return -1
}

func (b *LargeContextBackend) Stream(ctx context.Context, in Request, emit func(Event) error) error {
	if b.Primary == nil {
		return errors.New("large-context transport has no primary backend")
	}
	wireBudget, partBytes, maxDocumentBytes, maxParts := b.limits()
	split, ok, err := planLargeContextRequest(in, wireBudget, partBytes, maxDocumentBytes, maxParts)
	if err != nil {
		return err
	}
	if !ok {
		return b.Primary.Stream(ctx, in, emit)
	}
	selectedModel, err := b.selectModel(ctx, in.Model)
	if err != nil {
		return err
	}
	uploader := b.uploader()
	if uploader == nil {
		return contextError("oversized input requires a document uploader, but the selected transport does not provide one")
	}

	if os.Getenv("GPTWEB_DEBUG_WIRE") == "1" {
		log.Printf(
			"large-context: primary=%T input_bytes=%d envelope_bytes=%d parts=%d document_id=%s",
			b.Primary, split.inputBytes, split.documentLen, len(split.parts), split.documentID,
		)
	}

	attachments := make([]Attachment, len(split.parts))
	total := len(split.parts)
	const uploadWorkers = 4
	sem := make(chan struct{}, uploadWorkers)
	errs := make([]error, len(split.parts))
	var wg sync.WaitGroup
	for index, part := range split.parts {
		wg.Add(1)
		go func(index int, part []byte) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				errs[index] = ctx.Err()
				return
			}
			name := fmt.Sprintf("context-%s-part-%02d-of-%02d.jsonl", split.documentID, index+1, total)
			fileID, err := uploader.UploadDocument(ctx, name, part)
			if err != nil {
				errs[index] = fmt.Errorf("large-context part %d/%d failed to upload: %w", index+1, total, err)
				return
			}
			attachments[index] = Attachment{
				Name:       name,
				MIMEType:   "text/plain",
				DataBase64: "",
				FileID:     fileID,
				SizeBytes:  int64(len(part)),
			}
		}(index, part)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	for _, attachment := range attachments {
		if attachment.FileID == "" || attachment.SizeBytes <= 0 {
			return errors.New("large-context upload produced an incomplete attachment set")
		}
	}

	final := in
	final.Model = selectedModel
	final.Turns = split.wireTurns
	final.Attachments = append(append([]Attachment(nil), in.Attachments...), attachments...)
	if emit != nil {
		if err := emit(Event{Context: &ContextTransport{
			Mode:          "file-input",
			Model:         selectedModel,
			InputBytes:    int64(split.inputBytes),
			DocumentBytes: int64(split.documentLen),
			Parts:         len(split.parts),
		}}); err != nil {
			return err
		}
	}
	return b.Primary.Stream(ctx, final, emit)
}

// Models serves catalogs from the wrapped primary unchanged.
func (b *LargeContextBackend) Models(ctx context.Context) ([]Model, error) {
	if catalog, ok := b.Primary.(interface {
		Models(context.Context) ([]Model, error)
	}); ok {
		return catalog.Models(ctx)
	}
	return nil, &UpstreamError{StatusCode: 503, Message: "no model catalog behind the large-context transport"}
}

// GenerateImage delegates image generation to the wrapped primary unchanged.
func (b *LargeContextBackend) GenerateImage(ctx context.Context, in ImageGenerationRequest) (ImageGenerationResult, error) {
	if generator, ok := any(b.Primary).(interface {
		GenerateImage(context.Context, ImageGenerationRequest) (ImageGenerationResult, error)
	}); ok {
		return generator.GenerateImage(ctx, in)
	}
	return ImageGenerationResult{}, errors.New("no configured transport behind the large-context path supports image generation")
}
