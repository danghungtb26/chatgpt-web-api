package openai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

func TestResponsesReasoningHighContract(t *testing.T) {
	for _, tc := range []struct{ raw string; valid bool }{
		{`{"effort":"high"}`, true}, {`{"effort":"low"}`, false}, {`{"effort":"high","summary":"auto"}`, false},
	} {
		err := validateResponsesContract(map[string]json.RawMessage{"reasoning": json.RawMessage(tc.raw)})
		if (err == nil) != tc.valid { t.Errorf("reasoning %s: %v", tc.raw, err) }
	}
}

func TestChatCompletionRejectsUnknownParameter(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"made_up":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assertParamError(t, w, http.StatusBadRequest, "made_up", "unknown_parameter")
}

func TestChatCompletionRejectsSilentlyIgnoredSamplingParameters(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assertParamError(t, w, http.StatusBadRequest, "temperature", "unsupported_parameter")
}

func TestChatCompletionAcceptsFaithfulNoOpDefaults(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	body := `{
		"model":"auto",
		"messages":[{"role":"user","content":"hi"}],
		"n":1,
		"store":false,
		"tools":[],
		"tool_choice":"none",
		"modalities":["text"],
		"response_format":{"type":"text"},
		"stream_options":{"include_usage":false}
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestChatCompletionRejectsUnavailableUsageAccounting(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assertParamError(t, w, http.StatusBadRequest, "stream_options.include_usage", "unsupported_parameter")
}

func TestResponsesContractAcceptsPlainTextConfiguration(t *testing.T) {
	fields := map[string]json.RawMessage{
		"text":              json.RawMessage(`{"format":{"type":"text"}}`),
		"tools":             json.RawMessage(`[]`),
		"include":           json.RawMessage(`[]`),
		"store":             json.RawMessage(`false`),
		"output_modalities": json.RawMessage(`["text"]`),
	}
	if err := validateResponsesContract(fields); err != nil {
		t.Fatal(err)
	}
}

func TestResponsesContractRejectsStructuredOutputUntilMapped(t *testing.T) {
	fields := map[string]json.RawMessage{
		"text": json.RawMessage(`{"format":{"type":"json_schema","name":"answer","schema":{"type":"object"}}}`),
	}
	err := validateResponsesContract(fields)
	contract, ok := err.(*requestContractError)
	if !ok || contract.Param != "text.format" || contract.Code != "unsupported_parameter" {
		t.Fatalf("error=%#v", err)
	}
}

func TestEveryResponseHasRequestID(t *testing.T) {
	h := Handler{Backend: fakeBackend{}, APIKey: "secret"}.Routes()
	for _, tc := range []struct {
		name string
		req  *http.Request
	}{
		{name: "health", req: httptest.NewRequest(http.MethodGet, "/healthz", nil)},
		{name: "auth error", req: httptest.NewRequest(http.MethodGet, "/v1/models", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, tc.req)
			if got := w.Header().Get("X-Request-ID"); !strings.HasPrefix(got, "req_") {
				t.Fatalf("request id=%q", got)
			}
		})
	}
}

func TestRetrieveModelUsesAccountCatalog(t *testing.T) {
	h := Handler{Backend: catalogBackend{models: []chatgpt.Model{{ID: "gpt-5.6-thinking", Name: "GPT-5.6 Thinking"}}}}.Routes()
	req := httptest.NewRequest(http.MethodGet, "/v1/models/gpt-5.6-thinking", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var model ModelItem
	if err := json.Unmarshal(w.Body.Bytes(), &model); err != nil {
		t.Fatal(err)
	}
	if model.ID != "gpt-5.6-thinking" || model.Object != "model" {
		t.Fatalf("model=%#v", model)
	}
}

func TestRetrieveUnknownModelIs404(t *testing.T) {
	h := Handler{Backend: catalogBackend{models: []chatgpt.Model{{ID: "gpt-5.6-thinking"}}}}.Routes()
	req := httptest.NewRequest(http.MethodGet, "/v1/models/not-real", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assertParamError(t, w, http.StatusNotFound, "model", "model_not_found")
}

func assertParamError(t *testing.T, w *httptest.ResponseRecorder, status int, param, code string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Error.Param == nil || *out.Error.Param != param || out.Error.Code != code {
		t.Fatalf("error=%#v", out.Error)
	}
}
