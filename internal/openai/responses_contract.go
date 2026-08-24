package openai

import (
	"encoding/json"
	"fmt"
	"sort"
)

// UnmarshalJSON keeps the Responses surface forward-compatible at the JSON
// parser level without silently accepting semantics that the Web transport
// cannot faithfully provide. Supported no-op defaults are accepted; meaningful
// unsupported values return a requestContractError.
func (r *ResponsesRequest) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil {
		return &requestContractError{Code: "invalid_json", Message: "request body must be a JSON object"}
	}
	unknown := make([]string, 0)
	for field := range fields {
		if _, ok := responsesRequestFields[field]; !ok {
			unknown = append(unknown, field)
		}
	}
	if len(unknown) != 0 {
		sort.Strings(unknown)
		return unsupportedParam(unknown[0], fmt.Sprintf("unknown request parameter %q", unknown[0]), "unknown_parameter")
	}

	type plainResponsesRequest ResponsesRequest
	var decoded plainResponsesRequest
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if err := validateResponsesContract(fields); err != nil {
		return err
	}
	*r = ResponsesRequest(decoded)
	return nil
}
