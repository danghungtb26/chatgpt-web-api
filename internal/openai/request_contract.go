package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

const maxOpenAIRequestBody = 32 << 20

type requestContractError struct {
	Param   string
	Code    string
	Message string
}

func (e *requestContractError) Error() string { return e.Message }

var chatCompletionRequestFields = fieldSet(
	"audio", "frequency_penalty", "function_call", "functions", "logit_bias", "logprobs",
	"max_completion_tokens", "max_tokens", "messages", "metadata", "modalities", "model", "moderation",
	"n", "parallel_tool_calls", "prediction", "presence_penalty", "prompt_cache_key", "reasoning_effort",
	"response_format", "safety_identifier", "seed", "service_tier", "stop", "store", "stream",
	"stream_options", "temperature", "tool_choice", "tools", "top_logprobs", "top_p", "user",
	"verbosity", "web_search_options",
)

var completionRequestFields = fieldSet(
	"best_of", "echo", "frequency_penalty", "logit_bias", "logprobs", "max_tokens", "model", "n",
	"presence_penalty", "prompt", "seed", "stop", "stream", "stream_options", "suffix", "temperature",
	"top_p", "user",
)

var responsesRequestFields = fieldSet(
	"background", "context_management", "conversation", "generate", "include", "input", "instructions",
	"max_output_tokens", "max_tool_calls", "metadata", "modalities", "model", "output_modalities",
	"parallel_tool_calls", "previous_response_id", "prompt", "prompt_cache_key", "prompt_cache_retention",
	"reasoning", "safety_identifier", "service_tier", "store", "stream", "stream_options", "temperature",
	"text", "tool_choice", "tools", "top_logprobs", "top_p", "truncation", "user",
)

var imageGenerationRequestFields = fieldSet(
	"background", "model", "moderation", "n", "output_compression", "output_format", "partial_images",
	"prompt", "quality", "response_format", "size", "stream", "style", "user",
)

func validateImageGenerationContract(fields map[string]json.RawMessage, req ImageGenerationRequest) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return invalidParam("prompt", "prompt is required")
	}
	if len(req.Prompt) > 32000 {
		return invalidParam("prompt", "prompt must contain at most 32000 characters")
	}
	if req.N != 0 && req.N != 1 {
		return unsupportedParam("n", "only n=1 is supported", "unsupported_parameter")
	}
	if req.ResponseFormat != "" && req.ResponseFormat != "b64_json" {
		return unsupportedParam("response_format", "only response_format=b64_json is supported", "unsupported_parameter")
	}
	for _, param := range []string{"background", "moderation", "output_compression", "output_format", "partial_images", "quality", "size", "stream", "style", "user"} {
		if err := rejectNonNull(fields, param); err != nil {
			return err
		}
	}
	return nil
}

func fieldSet(fields ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		out[field] = struct{}{}
	}
	return out
}

func decodeContractRequest(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]struct{}) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOpenAIRequestBody))
	if err != nil {
		return nil, &requestContractError{Code: "invalid_json", Message: "invalid JSON request: " + err.Error()}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, &requestContractError{Code: "invalid_json", Message: "request body is required"}
	}

	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&fields); err != nil {
		return nil, &requestContractError{Code: "invalid_json", Message: "invalid JSON request: " + err.Error()}
	}
	if fields == nil {
		return nil, &requestContractError{Code: "invalid_json", Message: "request body must be a JSON object"}
	}
	if err := ensureJSONEOF(dec); err != nil {
		return nil, &requestContractError{Code: "invalid_json", Message: err.Error()}
	}

	unknown := make([]string, 0)
	for field := range fields {
		if _, ok := allowed[field]; !ok {
			unknown = append(unknown, field)
		}
	}
	if len(unknown) != 0 {
		sort.Strings(unknown)
		return nil, unsupportedParam(unknown[0], fmt.Sprintf("unknown request parameter %q", unknown[0]), "unknown_parameter")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return nil, &requestContractError{Code: "invalid_json", Message: "invalid JSON request: " + err.Error()}
	}
	return fields, nil
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err == io.EOF {
		return nil
	} else if err != nil {
		return fmt.Errorf("invalid JSON request: %w", err)
	}
	return fmt.Errorf("invalid JSON request: multiple JSON values are not allowed")
}

func validateChatCompletionContract(fields map[string]json.RawMessage) error {
	if err := allowNumber(fields, "n", 1); err != nil {
		return err
	}
	if err := allowFalse(fields, "logprobs"); err != nil {
		return err
	}
	if err := allowNumber(fields, "top_logprobs", 0); err != nil {
		return err
	}
	if err := allowNumber(fields, "frequency_penalty", 0); err != nil {
		return err
	}
	if err := allowNumber(fields, "presence_penalty", 0); err != nil {
		return err
	}
	if err := allowEmptyArray(fields, "tools"); err != nil {
		return err
	}
	if err := allowEmptyArray(fields, "functions"); err != nil {
		return err
	}
	if raw, ok := nonNullField(fields, "metadata"); ok {
		var metadata map[string]string
		if err := json.Unmarshal(raw, &metadata); err != nil {
			return invalidParam("metadata", "metadata must be an object with string values")
		}
		if err := validateMetadata(metadata); err != nil {
			return invalidParam("metadata", err.Error())
		}
	}
	if err := allowEmptyObject(fields, "logit_bias"); err != nil {
		return err
	}
	if err := allowTextModalities(fields, "modalities"); err != nil {
		return err
	}
	if err := allowTextResponseFormat(fields, "response_format"); err != nil {
		return err
	}
	if err := allowToolChoiceWithoutTools(fields, "tool_choice"); err != nil {
		return err
	}
	if err := allowToolChoiceWithoutTools(fields, "function_call"); err != nil {
		return err
	}
	if err := allowParallelToolFlag(fields); err != nil {
		return err
	}
	if err := allowEmptyStop(fields); err != nil {
		return err
	}
	if err := allowChatStreamOptions(fields); err != nil {
		return err
	}

	for _, param := range []string{
		"audio", "max_completion_tokens", "max_tokens", "moderation", "prediction", "prompt_cache_key",
		"reasoning_effort", "safety_identifier", "seed", "service_tier", "temperature", "top_p", "user",
		"verbosity", "web_search_options",
	} {
		if err := rejectNonNull(fields, param); err != nil {
			return err
		}
	}
	return nil
}

func validateCompletionContract(fields map[string]json.RawMessage, req CompletionRequest) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return invalidParam("prompt", "prompt is required and must be a non-empty string")
	}
	if err := allowNumber(fields, "n", 1); err != nil {
		return err
	}
	if err := allowNumber(fields, "best_of", 1); err != nil {
		return err
	}
	if err := allowFalse(fields, "echo"); err != nil {
		return err
	}
	if err := allowNumber(fields, "frequency_penalty", 0); err != nil {
		return err
	}
	if err := allowNumber(fields, "presence_penalty", 0); err != nil {
		return err
	}
	if err := allowNumber(fields, "logprobs", 0); err != nil {
		return err
	}
	if err := allowEmptyObject(fields, "logit_bias"); err != nil {
		return err
	}
	if err := allowEmptyStop(fields); err != nil {
		return err
	}
	if err := allowChatStreamOptions(fields); err != nil {
		return err
	}
	for _, param := range []string{"max_tokens", "seed", "suffix", "temperature", "top_p", "user"} {
		if err := rejectNonNull(fields, param); err != nil {
			return err
		}
	}
	return nil
}

func validateResponsesContract(fields map[string]json.RawMessage) error {
	if raw, ok := fields["reasoning"]; ok && string(raw) != "null" {
		var reasoning map[string]json.RawMessage
		if json.Unmarshal(raw, &reasoning) != nil || len(reasoning) != 1 || string(reasoning["effort"]) != `"high"` { return invalidParam("reasoning", "only reasoning.effort=high is supported") }
	}
	if err := allowFalse(fields, "background"); err != nil {
		return err
	}
	if err := allowEmptyArray(fields, "include"); err != nil {
		return err
	}
	if err := allowEmptyArray(fields, "tools"); err != nil {
		return err
	}
	if err := allowEmptyObject(fields, "metadata"); err != nil {
		return err
	}
	if err := allowToolChoiceWithoutTools(fields, "tool_choice"); err != nil {
		return err
	}
	if err := allowParallelToolFlag(fields); err != nil {
		return err
	}
	if err := allowTextModalities(fields, "modalities"); err != nil {
		return err
	}
	if err := allowTextModalities(fields, "output_modalities"); err != nil {
		return err
	}
	if err := allowTextConfiguration(fields); err != nil {
		return err
	}
	if err := allowResponsesStreamOptions(fields); err != nil {
		return err
	}
	if err := allowNumber(fields, "top_logprobs", 0); err != nil {
		return err
	}

	for _, param := range []string{
		"context_management", "generate", "max_output_tokens", "max_tool_calls", "prompt", "prompt_cache_key",
		"prompt_cache_retention", "safety_identifier", "service_tier", "temperature", "top_p",
		"truncation", "user",
	} {
		if err := rejectNonNull(fields, param); err != nil {
			return err
		}
	}
	return nil
}

func allowFalse(fields map[string]json.RawMessage, param string) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil || value {
		return unsupportedParam(param, fmt.Sprintf("%s=true is not supported by the ChatGPT Web transport", param), "unsupported_parameter")
	}
	return nil
}

func allowNumber(fields map[string]json.RawMessage, param string, allowed float64) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil || value != allowed {
		return unsupportedParam(param, fmt.Sprintf("only %s=%v is supported", param, allowed), "unsupported_parameter")
	}
	return nil
}

func allowEmptyArray(fields map[string]json.RawMessage, param string) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var value []json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil || len(value) != 0 {
		return unsupportedParam(param, fmt.Sprintf("non-empty %s is not supported", param), "unsupported_parameter")
	}
	return nil
}

func allowEmptyObject(fields map[string]json.RawMessage, param string) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil || len(value) != 0 {
		return unsupportedParam(param, fmt.Sprintf("non-empty %s is not supported", param), "unsupported_parameter")
	}
	return nil
}

func allowTextModalities(fields map[string]json.RawMessage, param string) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return invalidParam(param, fmt.Sprintf("%s must be an array", param))
	}
	if len(values) == 0 || (len(values) == 1 && values[0] == "text") {
		return nil
	}
	return unsupportedParam(param, "only text output is supported", "unsupported_parameter")
}

func allowTextResponseFormat(fields map[string]json.RawMessage, param string) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return invalidParam(param, "response_format must be an object")
	}
	if len(value) == 0 {
		return nil
	}
	var typ string
	if rawType, ok := value["type"]; ok {
		if err := json.Unmarshal(rawType, &typ); err != nil {
			return invalidParam(param, "response_format.type must be a string")
		}
	}
	if len(value) == 1 && typ == "text" {
		return nil
	}
	return unsupportedParam(param, "only response_format.type=text is supported", "unsupported_parameter")
}

func allowTextConfiguration(fields map[string]json.RawMessage) error {
	raw, ok := nonNullField(fields, "text")
	if !ok {
		return nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return invalidParam("text", "text must be an object")
	}
	if len(value) == 0 {
		return nil
	}
	for key := range value {
		if key != "format" {
			return unsupportedParam("text."+key, fmt.Sprintf("text.%s is not supported", key), "unsupported_parameter")
		}
	}
	formatRaw, ok := nonNullRaw(value["format"])
	if !ok {
		return nil
	}
	var format map[string]json.RawMessage
	if err := json.Unmarshal(formatRaw, &format); err != nil {
		return invalidParam("text.format", "text.format must be an object")
	}
	var typ string
	if rawType, ok := format["type"]; ok {
		if err := json.Unmarshal(rawType, &typ); err != nil {
			return invalidParam("text.format.type", "text.format.type must be a string")
		}
	}
	if len(format) == 0 || (len(format) == 1 && typ == "text") {
		return nil
	}
	return unsupportedParam("text.format", "only text.format.type=text is supported", "unsupported_parameter")
}

func allowToolChoiceWithoutTools(fields map[string]json.RawMessage, param string) error {
	raw, ok := nonNullField(fields, param)
	if !ok {
		return nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err == nil && (value == "none" || value == "auto") {
		return nil
	}
	return unsupportedParam(param, fmt.Sprintf("%s requires tool support, which is not implemented", param), "unsupported_parameter")
}

func allowParallelToolFlag(fields map[string]json.RawMessage) error {
	raw, ok := nonNullField(fields, "parallel_tool_calls")
	if !ok {
		return nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return invalidParam("parallel_tool_calls", "parallel_tool_calls must be a boolean")
	}
	return nil
}

func allowEmptyStop(fields map[string]json.RawMessage) error {
	raw, ok := nonNullField(fields, "stop")
	if !ok {
		return nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if single == "" {
			return nil
		}
		return unsupportedParam("stop", "non-empty stop sequences are not supported", "unsupported_parameter")
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil && len(many) == 0 {
		return nil
	}
	return unsupportedParam("stop", "non-empty stop sequences are not supported", "unsupported_parameter")
}

func allowChatStreamOptions(fields map[string]json.RawMessage) error {
	raw, ok := nonNullField(fields, "stream_options")
	if !ok {
		return nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return invalidParam("stream_options", "stream_options must be an object")
	}
	for key, rawValue := range value {
		if key != "include_usage" {
			return unsupportedParam("stream_options."+key, fmt.Sprintf("stream_options.%s is not supported", key), "unsupported_parameter")
		}
		if nonNull, ok := nonNullRaw(rawValue); ok {
			var include bool
			if err := json.Unmarshal(nonNull, &include); err != nil || include {
				return unsupportedParam("stream_options.include_usage", "exact token usage is not available from ChatGPT Web", "unsupported_parameter")
			}
		}
	}
	return nil
}

func allowResponsesStreamOptions(fields map[string]json.RawMessage) error {
	raw, ok := nonNullField(fields, "stream_options")
	if !ok {
		return nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return invalidParam("stream_options", "stream_options must be an object")
	}
	if len(value) != 0 {
		return unsupportedParam("stream_options", "non-empty stream_options are not supported", "unsupported_parameter")
	}
	return nil
}

func rejectNonNull(fields map[string]json.RawMessage, param string) error {
	if _, ok := nonNullField(fields, param); !ok {
		return nil
	}
	return unsupportedParam(param, fmt.Sprintf("%s is not supported by the ChatGPT Web transport", param), "unsupported_parameter")
}

func nonNullField(fields map[string]json.RawMessage, param string) (json.RawMessage, bool) {
	raw, ok := fields[param]
	if !ok {
		return nil, false
	}
	return nonNullRaw(raw)
}

func nonNullRaw(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

func unsupportedParam(param, message, code string) error {
	return &requestContractError{Param: param, Code: code, Message: message}
}

func invalidParam(param, message string) error {
	return &requestContractError{Param: param, Code: "invalid_value", Message: message}
}

func writeContractError(w http.ResponseWriter, err error) {
	contract, ok := err.(*requestContractError)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeParamError(w, http.StatusBadRequest, "invalid_request_error", contract.Code, contract.Param, contract.Message)
}

func trimJSON(raw json.RawMessage) string {
	return strings.TrimSpace(string(raw))
}
