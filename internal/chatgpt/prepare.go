package chatgpt

import "strings"

const requirementsContractVersion = "prepare-context-v1"

// PrepareContext contains only request-scoped, non-credential values that the
// gateway can derive faithfully. It is context for an operator-controlled
// broker, not a complete ChatGPT Web /conversation/prepare wire payload.
//
// In particular, it intentionally excludes prompts/messages, OAuth tokens,
// cookies, account identifiers, Sentinel material, conduit values, and browser-
// owned fields whose current values have not been established by observation.
type PrepareContext struct {
	Action               string            `json:"action"`
	ClientContextualInfo map[string]string `json:"client_contextual_info"`
	ClientPrepareState   string            `json:"client_prepare_state"`
	ConversationID       string            `json:"conversation_id,omitempty"`
	ConversationMode     map[string]string `json:"conversation_mode"`
	Model                string            `json:"model"`
	ParentMessageID      string            `json:"parent_message_id"`
	SupportedEncodings   []string          `json:"supported_encodings"`
	SupportsBuffering    bool              `json:"supports_buffering"`
	SystemHints          []string          `json:"system_hints"`
	Timezone             string            `json:"timezone"`
	TimezoneOffsetMin    int               `json:"timezone_offset_min"`
}

func buildPrepareContext(in Request, timezone string, timezoneOffsetMin int) PrepareContext {
	if strings.TrimSpace(timezone) == "" {
		timezone = "UTC"
	}
	parentMessageID := "client-created-root"
	conversationID := ""
	if strings.TrimSpace(in.ConversationID) != "" && strings.TrimSpace(in.ParentMessageID) != "" {
		conversationID = strings.TrimSpace(in.ConversationID)
		parentMessageID = strings.TrimSpace(in.ParentMessageID)
	}
	mode := map[string]string{"kind": "primary_assistant"}
	if in.ProjectID != "" {
		mode = map[string]string{"kind": "gizmo_interaction", "gizmo_id": in.ProjectID}
	}
	return PrepareContext{
		Action:               "next",
		ClientContextualInfo: map[string]string{"app_name": "chatgpt.com"},
		ClientPrepareState:   "none",
		ConversationID:       conversationID,
		ConversationMode:     mode,
		Model:                strings.TrimSpace(in.Model),
		ParentMessageID:      parentMessageID,
		SupportedEncodings:   []string{"v1"},
		SupportsBuffering:    true,
		SystemHints:          []string{},
		Timezone:             timezone,
		TimezoneOffsetMin:    timezoneOffsetMin,
	}
}
