package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
)

type largeContextCaptureBackend struct {
	mu       sync.Mutex
	request  Request
	uploads  map[string][]byte
	streamed bool
}

func (b *largeContextCaptureBackend) UploadDocument(_ context.Context, name string, data []byte) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.uploads == nil {
		b.uploads = make(map[string][]byte)
	}
	b.uploads[name] = append([]byte(nil), data...)
	return "upstream-" + name, nil
}

func (b *largeContextCaptureBackend) Stream(_ context.Context, in Request, emit func(Event) error) error {
	b.mu.Lock()
	b.request = in
	b.streamed = true
	b.mu.Unlock()
	return emit(Event{Done: true})
}

func (b *largeContextCaptureBackend) uploadedDocument() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	names := make([]string, 0, len(b.uploads))
	for name := range b.uploads {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []byte
	for _, name := range names {
		out = append(out, b.uploads[name]...)
	}
	return out
}

func TestLargeContextStreamPreservesRolesContinuationAndAttachments(t *testing.T) {
	backend := &largeContextCaptureBackend{}
	wrapper := &LargeContextBackend{
		Primary:          backend,
		WireBudget:       32 << 10,
		FilePartBytes:    64 << 10,
		MaxDocumentBytes: 1 << 20,
		MaxParts:         4,
	}
	in := Request{
		Model:           "gpt-5.6",
		ConversationID:  "conversation-123",
		ParentMessageID: "message-123",
		Turns: []Turn{
			{Role: "system", Text: "Return only the requested marker."},
			{Role: "user", Text: "earlier question"},
			{Role: "assistant", Text: "earlier answer"},
			{Role: "user", Text: strings.Repeat("context ", 16<<10) + "FINAL-MARKER"},
		},
		Attachments: []Attachment{{
			Name: "existing.txt", MIMEType: "text/plain", FileID: "existing-upstream-file", SizeBytes: 12,
		}},
	}
	if err := wrapper.Stream(context.Background(), in, func(Event) error { return nil }); err != nil {
		t.Fatalf("Stream returned %v", err)
	}
	got := backend.request
	if !backend.streamed {
		t.Fatal("primary backend was not called")
	}
	if got.ConversationID != in.ConversationID || got.ParentMessageID != in.ParentMessageID {
		t.Fatalf("continuation IDs changed: %#v", got)
	}
	if len(got.Turns) != 2 || got.Turns[0] != in.Turns[0] || got.Turns[1].Role != "user" {
		t.Fatalf("wire roles=%#v", got.Turns)
	}
	if !strings.Contains(got.Turns[1].Text, "FINAL-MARKER") {
		t.Fatalf("wire query lost final marker: %q", got.Turns[1].Text)
	}
	if len(got.Turns[1].Text) >= len(in.Turns[3].Text)/2 {
		t.Fatalf("wire query was not compacted: wire=%d original=%d", len(got.Turns[1].Text), len(in.Turns[3].Text))
	}
	if len(got.Attachments) < 2 || got.Attachments[0] != in.Attachments[0] {
		t.Fatalf("attachments=%#v", got.Attachments)
	}
	for _, attachment := range got.Attachments[1:] {
		if attachment.FileID == "" || attachment.SizeBytes <= 0 || attachment.DataBase64 != "" {
			t.Fatalf("bad uploaded attachment metadata: %#v", attachment)
		}
	}

	document := backend.uploadedDocument()
	lines := strings.Split(strings.TrimSpace(string(document)), "\n")
	if len(lines) != len(in.Turns)+1 {
		t.Fatalf("JSONL lines=%d want=%d", len(lines), len(in.Turns)+1)
	}
	var header largeContextEnvelopeHeader
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil || header.Format != largeContextEnvelopeVersion || header.MessageCount != len(in.Turns) {
		t.Fatalf("bad envelope header=%#v err=%v", header, err)
	}
	for index, line := range lines[1:] {
		var message largeContextEnvelopeMessage
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatalf("message %d: %v", index, err)
		}
		if message.Index != index || message.Role != in.Turns[index].Role || message.Content != in.Turns[index].Text {
			t.Fatalf("message %d changed", index)
		}
	}
}

func TestLargeContextStreamFailsClosedWithoutUploader(t *testing.T) {
	backend := &largeContextCaptureBackend{}
	wrapper := &LargeContextBackend{Primary: streamOnlyBackend{backend}, WireBudget: 32 << 10}
	err := wrapper.Stream(context.Background(), Request{
		Turns: []Turn{{Role: "user", Text: strings.Repeat("x", 64<<10)}},
	}, func(Event) error { return nil })
	if !errors.Is(err, ErrRequestTooLarge) || backend.streamed {
		t.Fatalf("err=%v streamed=%v", err, backend.streamed)
	}
}

func TestLargeContextStreamPinsAutoModel(t *testing.T) {
	backend := &largeContextCaptureBackend{}
	wrapper := &LargeContextBackend{Primary: backend, WireBudget: 32 << 10}
	err := wrapper.Stream(context.Background(), Request{
		Model: "auto",
		Turns: []Turn{{Role: "user", Text: strings.Repeat("x", 64<<10)}},
	}, func(Event) error { return nil })
	if err != nil || !backend.streamed || len(backend.uploads) == 0 {
		t.Fatalf("err=%v streamed=%v uploads=%d", err, backend.streamed, len(backend.uploads))
	}
	if backend.request.Model != DefaultLargeContextAutoModel {
		t.Fatalf("routed model=%q want=%q", backend.request.Model, DefaultLargeContextAutoModel)
	}
}

func TestLargeContextStreamUsesConfiguredAutoModel(t *testing.T) {
	backend := &largeContextCaptureBackend{}
	wrapper := &LargeContextBackend{
		Primary:    backend,
		WireBudget: 32 << 10,
		AutoModel:  "gpt-5.6-thinking",
	}
	err := wrapper.Stream(context.Background(), Request{
		Turns: []Turn{{Role: "user", Text: strings.Repeat("x", 64<<10)}},
	}, func(Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if backend.request.Model != "gpt-5.6-thinking" {
		t.Fatalf("routed model=%q", backend.request.Model)
	}
}

type streamOnlyBackend struct{ backend *largeContextCaptureBackend }

func (b streamOnlyBackend) Stream(ctx context.Context, in Request, emit func(Event) error) error {
	return b.backend.Stream(ctx, in, emit)
}

func TestLargeContextMillionTokenQualificationShapeUsesOneFile(t *testing.T) {
	// The live qualification tool labels this as an estimate: one million
	// whitespace-delimited low-entropy lexemes approximate one million tokens
	// for current GPT tokenizers without claiming an exact tokenizer count.
	text := strings.Repeat(" x", 1_000_000) + "\nReturn the marker at the end."
	plan, ok, err := planLargeContextRequest(
		Request{Turns: []Turn{{Role: "user", Text: text}}},
		largeContextWireBudget,
		DefaultLargeContextFilePartBytes,
		DefaultLargeContextMaxDocumentBytes,
		LargeContextMaxParts,
	)
	if err != nil || !ok {
		t.Fatalf("1M shape did not plan: ok=%v err=%v", ok, err)
	}
	if len(plan.parts) != 1 {
		t.Fatalf("parts=%d want=1 (envelope=%d bytes)", len(plan.parts), plan.documentLen)
	}
	if estimatedConversationWireBytes(plan.wireTurns) > largeContextWireBudget {
		t.Fatalf("compact wire estimate=%d", estimatedConversationWireBytes(plan.wireTurns))
	}
}
