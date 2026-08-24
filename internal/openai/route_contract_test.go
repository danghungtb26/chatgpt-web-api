package openai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestUnknownRouteReturnsOpenAIStyleJSON(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodGet, "/v1/not-real", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content-type=%q", got)
	}
	var out ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Error.Type != "invalid_request_error" || out.Error.Code != "not_found" {
		t.Fatalf("error=%#v", out.Error)
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing X-Request-ID")
	}
}

func TestWrongMethodReturnsJSONAndAllowHeader(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodGet, "/v1/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("allow=%q", got)
	}
	var out ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Error.Code != "method_not_allowed" {
		t.Fatalf("error=%#v", out.Error)
	}
}

func TestExpandedRoutesAreKnownToContractGuard(t *testing.T) {
	tests := []struct {
		path    string
		methods []string
	}{
		{"/v1/chat/completions", []string{http.MethodGet, http.MethodPost}},
		{"/v1/chat/completions/chatcmpl_1", []string{http.MethodGet, http.MethodPost, http.MethodDelete}},
		{"/v1/chat/completions/chatcmpl_1/messages", []string{http.MethodGet}},
		{"/v1/vision/analyze", []string{http.MethodPost}},
		{"/v1/images/variations", []string{http.MethodPost}},
		{"/v1/conversations", []string{http.MethodPost}},
		{"/v1/conversations/conv_1", []string{http.MethodGet, http.MethodPost, http.MethodDelete}},
		{"/v1/conversations/conv_1/items", []string{http.MethodGet, http.MethodPost}},
		{"/v1/conversations/conv_1/items/msg_1", []string{http.MethodGet, http.MethodDelete}},
		{"/v1/uploads", []string{http.MethodPost}},
		{"/v1/uploads/upload_1/parts", []string{http.MethodPost}},
		{"/v1/uploads/upload_1/complete", []string{http.MethodPost}},
		{"/v1/uploads/upload_1/cancel", []string{http.MethodPost}},
		{"/v1/batches", []string{http.MethodGet, http.MethodPost}},
		{"/v1/batches/batch_1", []string{http.MethodGet}},
		{"/v1/batches/batch_1/cancel", []string{http.MethodPost}},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			allowed, known := allowedMethods(test.path)
			if !known {
				t.Fatal("route is not known")
			}
			for _, method := range test.methods {
				if !slices.Contains(allowed, method) {
					t.Fatalf("method %s is not allowed: %v", method, allowed)
				}
			}
		})
	}
}
