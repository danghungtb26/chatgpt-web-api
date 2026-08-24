package openai

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
)

// responsesHTTPContract validates the official request envelope before the
// Responses decoder runs, then restores the exact body for the normal handler.
// This gives unsupported Responses parameters the same `param` and `code`
// precision as Chat Completions without changing stream behavior.
func responsesHTTPContract(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			next.ServeHTTP(w, r)
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOpenAIRequestBody))
		if err != nil {
			writeContractError(w, &requestContractError{Code: "invalid_json", Message: "invalid JSON request: " + err.Error()})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))

		if len(bytes.TrimSpace(body)) == 0 {
			writeContractError(w, &requestContractError{Code: "invalid_json", Message: "request body is required"})
			return
		}
		var fields map[string]json.RawMessage
		dec := json.NewDecoder(bytes.NewReader(body))
		if err := dec.Decode(&fields); err != nil {
			writeContractError(w, &requestContractError{Code: "invalid_json", Message: "invalid JSON request: " + err.Error()})
			return
		}
		if fields == nil {
			writeContractError(w, &requestContractError{Code: "invalid_json", Message: "request body must be a JSON object"})
			return
		}
		if err := ensureJSONEOF(dec); err != nil {
			writeContractError(w, &requestContractError{Code: "invalid_json", Message: err.Error()})
			return
		}
		unknown := make([]string, 0)
		for field := range fields {
			if _, ok := responsesRequestFields[field]; !ok {
				unknown = append(unknown, field)
			}
		}
		if len(unknown) != 0 {
			sort.Strings(unknown)
			field := unknown[0]
			writeContractError(w, unsupportedParam(field, "unknown request parameter \""+field+"\"", "unknown_parameter"))
			return
		}
		if err := validateResponsesContract(fields); err != nil {
			writeContractError(w, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}
