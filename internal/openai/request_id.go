package openai

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

var fallbackRequestID atomic.Uint64

func requestIDMiddleware(next http.Handler) http.Handler {
	guarded := apiRouteContract(responsesHTTPContract(next))
	logged := requestLogMiddleware(guarded)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := newRequestID()
		w.Header().Set("X-Request-ID", requestID)
		r = r.WithContext(chatgpt.WithRequestID(r.Context(), requestID))
		logged.ServeHTTP(w, r)
	})
}

// Shared method tables keep allowedMethods allocation-free per request; the
// slices are read-only once initialized.
var (
	methodsGetHead     = []string{http.MethodGet, http.MethodHead}
	methodsGetPost     = []string{http.MethodGet, http.MethodHead, http.MethodPost}
	methodsModify      = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete}
	methodsFileItem    = []string{http.MethodGet, http.MethodDelete, http.MethodHead}
	methodsItemDelete  = []string{http.MethodGet, http.MethodHead, http.MethodDelete}
	methodsPost        = []string{http.MethodPost}
)

func apiRouteContract(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, known := allowedMethods(r.URL.Path)
		if !known {
			writeParamError(w, http.StatusNotFound, "invalid_request_error", "not_found", "", fmt.Sprintf("Unknown request URL: %s", r.URL.Path))
			return
		}
		if !methodAllowed(r.Method, allowed) {
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			writeParamError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "", fmt.Sprintf("Method %s is not allowed for %s", r.Method, r.URL.Path))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func allowedMethods(path string) ([]string, bool) {
	switch path {
	case "/healthz", "/v1/models", "/v1/chatgpt/projects":
		return methodsGetHead, true
	case "/v1/files", "/v1/chat/completions", "/v1/batches":
		return methodsGetPost, true
	case "/v1/conversations", "/v1/uploads", "/v1/completions", "/v1/responses", "/v1/vision/analyze", "/v1/images/generations", "/v1/images/edits", "/v1/images/variations":
		return methodsPost, true
	}
	if strings.HasPrefix(path, "/v1/models/") && strings.TrimPrefix(path, "/v1/models/") != "" {
		return methodsGetHead, true
	}
	if suffix := strings.TrimPrefix(path, "/v1/files/"); suffix != path && suffix != "" && !strings.Contains(suffix, "/") {
		return methodsFileItem, true
	}
	if suffix := strings.TrimPrefix(path, "/v1/files/"); strings.HasSuffix(suffix, "/content") && strings.Count(suffix, "/") == 1 && strings.TrimSuffix(suffix, "/content") != "" {
		return methodsGetHead, true
	}
	if suffix := strings.TrimPrefix(path, "/v1/responses/"); suffix != path && suffix != "" && !strings.Contains(suffix, "/") {
		return methodsFileItem, true
	}
	if suffix := strings.TrimPrefix(path, "/v1/responses/"); strings.HasSuffix(suffix, "/input_items") && strings.Count(suffix, "/") == 1 && strings.TrimSuffix(suffix, "/input_items") != "" {
		return methodsGetHead, true
	}
	if suffix := strings.TrimPrefix(path, "/v1/responses/"); suffix != path && strings.Count(suffix, "/") == 2 {
		parts := strings.Split(suffix, "/")
		if parts[0] != "" && parts[1] == "input_items" && parts[2] != "" {
			return methodsGetHead, true
		}
	}
	if _, ok := routeParts(path, "/v1/chat/completions/", 1); ok {
		return methodsModify, true
	}
	if parts, ok := routeParts(path, "/v1/chat/completions/", 2); ok && parts[1] == "messages" {
		return methodsGetHead, true
	}
	if _, ok := routeParts(path, "/v1/conversations/", 1); ok {
		return methodsModify, true
	}
	if parts, ok := routeParts(path, "/v1/conversations/", 2); ok && parts[1] == "items" {
		return methodsGetPost, true
	}
	if parts, ok := routeParts(path, "/v1/conversations/", 3); ok && parts[1] == "items" {
		return methodsItemDelete, true
	}
	if parts, ok := routeParts(path, "/v1/uploads/", 2); ok && (parts[1] == "parts" || parts[1] == "complete" || parts[1] == "cancel") {
		return methodsPost, true
	}
	if _, ok := routeParts(path, "/v1/batches/", 1); ok {
		return methodsGetHead, true
	}
	if parts, ok := routeParts(path, "/v1/batches/", 2); ok && parts[1] == "cancel" {
		return methodsPost, true
	}
	return nil, false
}

func routeParts(path, prefix string, count int) ([]string, bool) {
	suffix := strings.TrimPrefix(path, prefix)
	if suffix == path || suffix == "" {
		return nil, false
	}
	parts := strings.Split(suffix, "/")
	if len(parts) != count {
		return nil, false
	}
	for _, part := range parts {
		if part == "" {
			return nil, false
		}
	}
	return parts, true
}

func methodAllowed(method string, allowed []string) bool {
	for _, candidate := range allowed {
		if method == candidate {
			return true
		}
	}
	return false
}

func newRequestID() string {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err == nil {
		id := make([]byte, 4+2*len(entropy))
		copy(id, "req_")
		hex.Encode(id[4:], entropy[:])
		return string(id)
	}
	return fmt.Sprintf("req_fallback_%016x", fallbackRequestID.Add(1))
}
