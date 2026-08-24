package openai

import (
	"encoding/json"
	"os"
	"testing"
)

func TestOpenAPIDocumentTracksImplementedTextRoutes(t *testing.T) {
	body, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		OpenAPI    string                     `json:"openapi"`
		Paths      map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("invalid OpenAPI JSON: %v", err)
	}
	if document.OpenAPI != "3.1.0" {
		t.Fatalf("openapi=%q", document.OpenAPI)
	}

	for _, path := range []string{
		"/v1/models",
		"/v1/models/{model}",
		"/v1/completions",
		"/v1/chat/completions",
		"/v1/chat/completions/{completion_id}",
		"/v1/chat/completions/{completion_id}/messages",
		"/v1/vision/analyze",
		"/v1/files",
		"/v1/files/{file_id}",
		"/v1/files/{file_id}/content",
		"/v1/images/generations",
		"/v1/images/edits",
		"/v1/images/variations",
		"/v1/conversations",
		"/v1/conversations/{conversation_id}",
		"/v1/conversations/{conversation_id}/items",
		"/v1/conversations/{conversation_id}/items/{item_id}",
		"/v1/uploads",
		"/v1/uploads/{upload_id}/parts",
		"/v1/uploads/{upload_id}/complete",
		"/v1/uploads/{upload_id}/cancel",
		"/v1/batches",
		"/v1/batches/{batch_id}",
		"/v1/batches/{batch_id}/cancel",
		"/v1/responses",
		"/v1/responses/{response_id}",
		"/v1/responses/{response_id}/input_items",
		"/v1/responses/{response_id}/input_items/{input_item_id}",
	} {
		if _, ok := document.Paths[path]; !ok {
			t.Fatalf("OpenAPI document is missing %s", path)
		}
	}
	for _, unsupported := range []string{
		"/v1/audio/speech",
		"/v1/embeddings",
	} {
		if _, ok := document.Paths[unsupported]; ok {
			t.Fatalf("OpenAPI document claims unsupported path %s", unsupported)
		}
	}
	for _, schema := range []string{
		"ErrorResponse",
		"ModelList",
		"CompletionRequest",
		"CompletionResponse",
		"ChatCompletionRequest",
		"ChatCompletionResponse",
		"ImageGenerationRequest",
		"ImageGenerationResponse",
		"ImageEditRequest",
		"ImageVariationRequest",
		"VisionAnalyzeRequest",
		"FileObject",
		"FileList",
		"FileUploadRequest",
		"DeletedFile",
		"FilePart",
		"ResponsesRequest",
		"ResponseObject",
		"Conversation",
		"ConversationItem",
		"ConversationItemList",
		"Upload",
		"UploadPart",
		"Batch",
		"BatchList",
		"StoredChatList",
	} {
		if _, ok := document.Components.Schemas[schema]; !ok {
			t.Fatalf("OpenAPI document is missing schema %s", schema)
		}
	}
}
