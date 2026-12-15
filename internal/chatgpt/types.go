package chatgpt

type Turn struct {
	Role string
	Text string
}

type Attachment struct {
	Name       string `json:"name"`
	MIMEType   string `json:"mime_type"`
	DataBase64 string `json:"data_base64"`
	FileID     string `json:"file_id,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

type ImageGenerationRequest struct {
	Model       string       `json:"model"`
	Prompt      string       `json:"prompt"`
	N           int          `json:"n"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

type GeneratedImage struct {
	MIMEType   string `json:"mime_type"`
	DataBase64 string `json:"data_base64"`
}

type ImageGenerationResult struct {
	Created int64            `json:"created"`
	Images  []GeneratedImage `json:"images"`
}

type Request struct {
	Model           string
	ThinkingEffort  string
	Turns           []Turn
	ConversationID  string
	ParentMessageID string
	ProjectID       string
	Attachments     []Attachment
	// HistoryDisabled overrides the default temporary-chat behavior when
	// non-nil. Multi-turn synthesized conversations must set false so the
	// server keeps the exchange and accepts continuations.
	HistoryDisabled *bool
}

type FeatureLimit struct {
	FeatureName string
	Remaining   float64
	ResetAfter  string
}

type ReasoningProgress struct {
	Percent             *float64
	InitialText         string
	FinishedText        string
	FinishedDurationSec *float64
	ThinkingEffort      string
}

// ContextTransport reports how an oversized request was compacted for the Web
// conversation wire. It contains counts only; no prompt text or upstream IDs.
type ContextTransport struct {
	Mode          string
	Model         string
	InputBytes    int64
	DocumentBytes int64
	Parts         int
}

type Event struct {
	Text               string
	Done               bool
	ConversationID     string
	AssistantMessageID string
	ResolvedModel      string
	Limits             []FeatureLimit
	// ToolUsed reports a structurally observed internal Web tool invocation.
	// It never contains tool arguments, code, output, file paths, or IDs.
	ToolUsed string
	Progress *ReasoningProgress
	Context  *ContextTransport
	// AssetPointers carries generated-media references (sediment://,
	// file-service://) observed during the turn, most useful on the terminal
	// Done event of an image-generation turn.
	AssetPointers []string
}
