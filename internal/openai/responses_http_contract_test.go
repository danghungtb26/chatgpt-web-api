package openai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesUnknownParameterReturnsParamAndCode(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","made_up":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assertParamError(t, w, http.StatusBadRequest, "made_up", "unknown_parameter")
}

func TestResponsesStructuredOutputReturnsParamAndCode(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model":"auto",
		"input":"hi",
		"text":{"format":{"type":"json_schema","name":"answer","schema":{"type":"object"}}}
	}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assertParamError(t, w, http.StatusBadRequest, "text.format", "unsupported_parameter")
}

func TestResponsesPlainTextDefaultsReachHandler(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model":"auto",
		"input":"hi",
		"store":false,
		"tools":[],
		"include":[],
		"text":{"format":{"type":"text"}},
		"output_modalities":["text"]
	}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ResponsesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Status != "completed" || len(out.Output) != 1 {
		t.Fatalf("response=%#v", out)
	}
}

func TestResponsesContractRejectsMultipleJSONValues(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi"} {"input":"again"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Error.Code != "invalid_json" {
		t.Fatalf("error=%#v", out.Error)
	}
}
