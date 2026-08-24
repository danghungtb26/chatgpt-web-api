package main

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	reportVersion          = "context-qualification-v2"
	defaultBaseURL         = "http://127.0.0.1:8788"
	defaultEstimatedTokens = 1_000_000
	minEstimatedTokens     = 1_024
	maxEstimatedTokens     = 4_000_000
	defaultMarkerCount     = 256
	minMarkerCount         = 32
	maxMarkerCount         = 512
	defaultTimeout         = 10 * time.Minute
	maxTimeout             = time.Hour
	maxResponseBody        = 1 << 20
	graderBinCount         = 32
	fillerToken            = "alpha"
	shareAPrefix           = "LCQA_A_"
	shareBPrefix           = "LCQA_B_"
	minimumSeedLength      = 8
	maximumSeedLength      = 128
)

type configuration struct {
	BaseURL         string
	APIKey          string
	Model           string
	Seed            string
	SeedSource      string
	EstimatedTokens int
	MarkerCount     int
	RequirePython   bool
	Timeout         time.Duration
}

type qualificationReport struct {
	Version              string   `json:"version"`
	Seed                 string   `json:"seed,omitempty"`
	SeedSource           string   `json:"seed_source,omitempty"`
	CorpusSHA256         string   `json:"corpus_sha256,omitempty"`
	CorpusBytes          int      `json:"corpus_bytes,omitempty"`
	EstimatedTokens      int      `json:"estimated_tokens"`
	EstimatedTokensExact bool     `json:"estimated_tokens_exact"`
	TokenEstimateMethod  string   `json:"token_estimate_method"`
	RequestedModel       string   `json:"requested_model,omitempty"`
	ResolvedModel        string   `json:"resolved_model,omitempty"`
	ContextMode          string   `json:"context_mode,omitempty"`
	ContextModel         string   `json:"context_model,omitempty"`
	ContextInputBytes    int64    `json:"context_input_bytes,omitempty"`
	ContextDocumentBytes int64    `json:"context_document_bytes,omitempty"`
	ContextParts         int      `json:"context_parts,omitempty"`
	ToolsUsed            []string `json:"tools_used"`
	PythonToolRequired   bool     `json:"python_tool_required"`
	ModelOutputBytes     int      `json:"model_output_bytes,omitempty"`
	ModelOutputSHA256    string   `json:"model_output_sha256,omitempty"`
	OutputFormatError    string   `json:"output_format_error,omitempty"`
	recallMetrics
	LatencyMS   int64  `json:"latency_ms"`
	HTTPStatus  int    `json:"http_status"`
	Status      string `json:"status"`
	FailureCode string `json:"failure_code,omitempty"`
	Success     bool   `json:"success"`
}

type recallMetrics struct {
	// Marker fields are compatibility aliases. In v2 a marker means one logical
	// key, and a key is a hit only when both of its independently placed shares
	// are exact.
	MarkerTotal int `json:"marker_total"`
	MarkerHits  int `json:"marker_hits"`

	LogicalKeyTotal int `json:"logical_key_total"`
	LogicalKeyHits  int `json:"logical_key_hits"`
	ShareTotal      int `json:"share_total"`
	ShareHits       int `json:"share_hits"`
	ShareATotal     int `json:"share_a_total"`
	ShareAHits      int `json:"share_a_hits"`
	ShareBTotal     int `json:"share_b_total"`
	ShareBHits      int `json:"share_b_hits"`
	StrataTotal     int `json:"strata_total"`

	PositionBinTotal       int   `json:"position_bin_total"`
	PositionBinsWithAnyHit int   `json:"position_bins_with_any_hit"`
	PositionBinsComplete   int   `json:"position_bins_complete"`
	PositionBinShareTotals []int `json:"position_bin_share_totals,omitempty"`
	PositionBinShareHits   []int `json:"position_bin_share_hits,omitempty"`

	HeadShareTotal   int `json:"head_share_total"`
	HeadShareHits    int `json:"head_share_hits"`
	MiddleShareTotal int `json:"middle_share_total"`
	MiddleShareHits  int `json:"middle_share_hits"`
	TailShareTotal   int `json:"tail_share_total"`
	TailShareHits    int `json:"tail_share_hits"`

	LongestMissingShareRun int `json:"longest_missing_share_run"`
}

type corpusShare struct {
	Kind     string
	Value    string
	Position int
	Stratum  int
}

type corpusKey struct {
	ID string
	A  corpusShare
	B  corpusShare
}

type corpusFixture struct {
	Text            string
	SHA256          string
	EstimatedTokens int
	Keys            []corpusKey
	Shares          []corpusShareRef
}

type corpusShareRef struct {
	KeyID string
	Share corpusShare
}

type returnedShares struct {
	A    string
	B    string
	HasA bool
	HasB bool
}

type chatCompletionRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
	Store    bool          `json:"store"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatCompletionResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

type configurationError struct {
	code string
}

func (e *configurationError) Error() string { return e.code }

func main() {
	cfg, err := loadConfiguration()
	if err != nil {
		report := baseReport(configuration{})
		report.Status = "configuration_error"
		report.FailureCode = safeFailureCode(err, "invalid_configuration")
		writeReport(report)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	report := runQualification(ctx, cfg, &http.Client{Timeout: cfg.Timeout})
	writeReport(report)
	if !report.Success {
		os.Exit(1)
	}
}

func loadConfiguration() (configuration, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("GPTWEB_CONTEXT_SMOKE_BASE_URL")), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return configuration{}, &configurationError{code: "invalid_base_url"}
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return configuration{}, &configurationError{code: "invalid_base_url"}
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return configuration{}, &configurationError{code: "invalid_base_url"}
	}

	model := strings.TrimSpace(os.Getenv("GPTWEB_CONTEXT_SMOKE_MODEL"))
	if model == "" {
		return configuration{}, &configurationError{code: "model_required"}
	}
	if !safeModelID(model) {
		return configuration{}, &configurationError{code: "invalid_model"}
	}

	estimatedTokens, err := positiveEnvironmentInt(
		"GPTWEB_CONTEXT_SMOKE_ESTIMATED_TOKENS",
		defaultEstimatedTokens,
		minEstimatedTokens,
		maxEstimatedTokens,
	)
	if err != nil {
		return configuration{}, &configurationError{code: "invalid_estimated_tokens"}
	}
	markerCount, err := positiveEnvironmentInt(
		"GPTWEB_CONTEXT_SMOKE_MARKERS",
		defaultMarkerCount,
		minMarkerCount,
		maxMarkerCount,
	)
	if err != nil || markerCount*2 > estimatedTokens {
		return configuration{}, &configurationError{code: "invalid_marker_count"}
	}
	timeoutSeconds, err := positiveEnvironmentInt(
		"GPTWEB_CONTEXT_SMOKE_TIMEOUT_SECONDS",
		int(defaultTimeout/time.Second),
		1,
		int(maxTimeout/time.Second),
	)
	if err != nil {
		return configuration{}, &configurationError{code: "invalid_timeout"}
	}
	requirePython, err := booleanEnvironment("GPTWEB_CONTEXT_SMOKE_REQUIRE_PYTHON_TOOL", true)
	if err != nil {
		return configuration{}, &configurationError{code: "invalid_require_python_tool"}
	}

	seed := strings.TrimSpace(os.Getenv("GPTWEB_CONTEXT_SMOKE_SEED"))
	seedSource := "environment"
	if seed == "" {
		seed, err = randomSeed()
		if err != nil {
			return configuration{}, &configurationError{code: "seed_generation_failed"}
		}
		seedSource = "crypto_random"
	}
	if !safeSeed(seed) {
		return configuration{}, &configurationError{code: "invalid_seed"}
	}

	return configuration{
		BaseURL:         baseURL,
		APIKey:          strings.TrimSpace(os.Getenv("GPTWEB_CONTEXT_SMOKE_API_KEY")),
		Model:           model,
		Seed:            seed,
		SeedSource:      seedSource,
		EstimatedTokens: estimatedTokens,
		MarkerCount:     markerCount,
		RequirePython:   requirePython,
		Timeout:         time.Duration(timeoutSeconds) * time.Second,
	}, nil
}

func positiveEnvironmentInt(name string, fallback, minimum, maximum int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, errors.New("integer environment value is out of range")
	}
	return value, nil
}

func booleanEnvironment(name string, fallback bool) (bool, error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	if raw == "" {
		return fallback, nil
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, errors.New("boolean environment value is invalid")
	}
}

func randomSeed() (string, error) {
	value := make([]byte, 32)
	if _, err := io.ReadFull(cryptorand.Reader, value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func baseReport(cfg configuration) qualificationReport {
	return qualificationReport{
		Version:              reportVersion,
		Seed:                 cfg.Seed,
		SeedSource:           cfg.SeedSource,
		EstimatedTokens:      cfg.EstimatedTokens,
		EstimatedTokensExact: false,
		TokenEstimateMethod:  "whitespace-token heuristic; not an exact model tokenizer count",
		RequestedModel:       cfg.Model,
		ToolsUsed:            []string{},
		PythonToolRequired:   cfg.RequirePython,
		recallMetrics: recallMetrics{
			MarkerTotal:     cfg.MarkerCount,
			LogicalKeyTotal: cfg.MarkerCount,
			ShareTotal:      cfg.MarkerCount * 2,
			ShareATotal:     cfg.MarkerCount,
			ShareBTotal:     cfg.MarkerCount,
			StrataTotal:     cfg.MarkerCount * 2,
		},
		Status: "not_started",
	}
}

func runQualification(ctx context.Context, cfg configuration, client *http.Client) qualificationReport {
	report := baseReport(cfg)
	fixture, err := buildCorpus(cfg.EstimatedTokens, cfg.MarkerCount, cfg.Seed)
	if err != nil {
		report.Status = "local_error"
		report.FailureCode = "build_corpus_failed"
		return report
	}
	report.CorpusSHA256 = fixture.SHA256
	report.CorpusBytes = len(fixture.Text)
	report.recallMetrics = emptyRecallMetrics(fixture)

	payload, err := json.Marshal(chatCompletionRequest{
		Model: cfg.Model,
		Messages: []chatMessage{{
			Role:    "user",
			Content: qualificationPrompt(fixture),
		}},
		Stream: false,
		Store:  false,
	})
	if err != nil {
		report.Status = "local_error"
		report.FailureCode = "encode_request_failed"
		return report
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		report.Status = "local_error"
		report.FailureCode = "create_request_failed"
		return report
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		report.LatencyMS = time.Since(started).Milliseconds()
		report.Status = "transport_error"
		report.FailureCode = "gateway_request_failed"
		return report
	}
	defer resp.Body.Close()
	report.HTTPStatus = resp.StatusCode
	body, readErr := readBounded(resp.Body, maxResponseBody)
	report.LatencyMS = time.Since(started).Milliseconds()
	if readErr != nil {
		report.Status = "invalid_response"
		report.FailureCode = "response_body_invalid"
		return report
	}
	if resolved := strings.TrimSpace(resp.Header.Get("X-GPTWeb-Resolved-Model")); resolved != "" {
		if !safeResolvedModel(resolved) {
			report.Status = "invalid_response"
			report.FailureCode = "unsafe_resolved_model"
			return report
		}
		report.ResolvedModel = resolved
	}
	if resp.StatusCode != http.StatusOK {
		report.Status = "http_error"
		report.FailureCode = "gateway_rejected_request"
		return report
	}
	contextMode := strings.TrimSpace(resp.Header.Get("X-GPTWeb-Context-Mode"))
	contextModel := strings.TrimSpace(resp.Header.Get("X-GPTWeb-Context-Model"))
	if contextModel != "" && !safeResolvedModel(contextModel) {
		report.Status = "invalid_response"
		report.FailureCode = "unsafe_context_model"
		return report
	}
	toolsUsed, toolsErr := parseToolsUsed(resp.Header.Get("X-GPTWeb-Tools-Used"))
	if toolsErr != nil {
		report.Status = "invalid_response"
		report.FailureCode = "unsafe_tools_used"
		return report
	}
	contextInputBytes, inputErr := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-GPTWeb-Context-Input-Bytes")), 10, 64)
	contextDocumentBytes, documentErr := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-GPTWeb-Context-Document-Bytes")), 10, 64)
	contextParts, partsErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-GPTWeb-Context-Parts")))
	if contextMode != "file-input" || inputErr != nil || documentErr != nil || partsErr != nil ||
		contextInputBytes < int64(report.CorpusBytes) || contextDocumentBytes < int64(report.CorpusBytes) ||
		contextParts < 1 || contextParts > 10 {
		report.Status = "invalid_response"
		report.FailureCode = "context_transport_unconfirmed"
		return report
	}
	report.ContextMode = contextMode
	report.ContextModel = contextModel
	report.ContextInputBytes = contextInputBytes
	report.ContextDocumentBytes = contextDocumentBytes
	report.ContextParts = contextParts
	report.ToolsUsed = toolsUsed

	response, err := decodeChatCompletion(body)
	if err != nil {
		report.Status = "invalid_response"
		report.FailureCode = "chat_completion_invalid"
		return report
	}
	if report.ResolvedModel == "" {
		resolved := strings.TrimSpace(response.Model)
		if !safeResolvedModel(resolved) {
			report.Status = "invalid_response"
			report.FailureCode = "resolved_model_missing"
			return report
		}
		report.ResolvedModel = resolved
	}

	modelOutput := response.Choices[0].Message.Content
	report.ModelOutputBytes = len(modelOutput)
	outputSum := sha256.Sum256([]byte(modelOutput))
	report.ModelOutputSHA256 = hex.EncodeToString(outputSum[:])
	metrics, exact, err := gradeQualificationOutput(modelOutput, fixture)
	report.recallMetrics = metrics
	if err != nil {
		report.Status = "invalid_model_output"
		report.FailureCode = "qualification_json_invalid"
		report.OutputFormatError = safeOutputFormatError(err)
		return report
	}
	if !exact {
		report.Status = "recall_mismatch"
		report.FailureCode = "shares_missing_or_incorrect"
		return report
	}
	if cfg.RequirePython && !containsString(report.ToolsUsed, "python") {
		report.Status = "evidence_unconfirmed"
		report.FailureCode = "full_scan_tool_unconfirmed"
		return report
	}
	report.Status = "passed"
	report.Success = true
	return report
}

func safeOutputFormatError(err error) string {
	if err == nil {
		return ""
	}
	// Every grader/parser error is a fixed local string. Keep a strict
	// character/length filter anyway so future decoder changes cannot echo model
	// content into the credential-safe report.
	value := strings.ToLower(strings.TrimSpace(err.Error()))
	if len(value) > 96 {
		return "invalid_json_shape"
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' || r == '_' || r == '-' {
			continue
		}
		return "invalid_json_shape"
	}
	return strings.ReplaceAll(value, " ", "_")
}

func buildCorpus(estimatedTokens, markerCount int, seed string) (corpusFixture, error) {
	shareCount := markerCount * 2
	if estimatedTokens < 1 || markerCount < 1 || shareCount > estimatedTokens || !safeSeed(seed) {
		return corpusFixture{}, errors.New("invalid corpus parameters")
	}

	order := make([]int, markerCount)
	orderDigest := make([][sha256.Size]byte, markerCount)
	for index := 0; index < markerCount; index++ {
		order[index] = index
		orderDigest[index] = derivedDigest(seed, "stratum", index)
	}
	sort.Slice(order, func(left, right int) bool {
		comparison := bytes.Compare(orderDigest[order[left]][:], orderDigest[order[right]][:])
		if comparison == 0 {
			return order[left] < order[right]
		}
		return comparison < 0
	})
	firstHalfStratum := make([]int, markerCount)
	for stratum, keyIndex := range order {
		firstHalfStratum[keyIndex] = stratum
	}

	keys := make([]corpusKey, markerCount)
	shares := make([]corpusShareRef, 0, shareCount)
	byPosition := make(map[int]corpusShareRef, shareCount)
	seenIDs := make(map[string]struct{}, markerCount)
	for index := 0; index < markerCount; index++ {
		keyID := "k_" + derivedHex(seed, "key", index, 12)
		if _, duplicate := seenIDs[keyID]; duplicate {
			return corpusFixture{}, errors.New("derived logical key collision")
		}
		seenIDs[keyID] = struct{}{}
		aStratum := firstHalfStratum[index]
		bStratum := aStratum + markerCount
		key := corpusKey{
			ID: keyID,
			A: corpusShare{
				Kind:     "a",
				Value:    "s_" + derivedHex(seed, "share-a", index, 12),
				Position: stratumCenter(estimatedTokens, shareCount, aStratum),
				Stratum:  aStratum,
			},
			B: corpusShare{
				Kind:     "b",
				Value:    "s_" + derivedHex(seed, "share-b", index, 12),
				Position: stratumCenter(estimatedTokens, shareCount, bStratum),
				Stratum:  bStratum,
			},
		}
		keys[index] = key
		for _, share := range []corpusShare{key.A, key.B} {
			reference := corpusShareRef{KeyID: key.ID, Share: share}
			if _, duplicate := byPosition[share.Position]; duplicate {
				return corpusFixture{}, errors.New("share positions collided")
			}
			byPosition[share.Position] = reference
			shares = append(shares, reference)
		}
	}
	sort.Slice(shares, func(left, right int) bool {
		return shares[left].Share.Stratum < shares[right].Share.Stratum
	})

	var corpus strings.Builder
	corpus.Grow(estimatedTokens * (len(fillerToken) + 1))
	for position := 0; position < estimatedTokens; position++ {
		if share, ok := byPosition[position]; ok {
			corpus.WriteString(shareAssignment(share))
		} else {
			corpus.WriteString(fillerToken)
		}
		if (position+1)%128 == 0 {
			corpus.WriteByte('\n')
		} else {
			corpus.WriteByte(' ')
		}
	}

	text := corpus.String()
	sum := sha256.Sum256([]byte(text))
	return corpusFixture{
		Text:            text,
		SHA256:          hex.EncodeToString(sum[:]),
		EstimatedTokens: estimatedTokens,
		Keys:            keys,
		Shares:          shares,
	}, nil
}

func derivedDigest(seed, purpose string, index int) [sha256.Size]byte {
	return sha256.Sum256([]byte(seed + "\x00" + purpose + "\x00" + strconv.Itoa(index)))
}

func derivedHex(seed, purpose string, index, byteCount int) string {
	digest := derivedDigest(seed, purpose, index)
	return hex.EncodeToString(digest[:byteCount])
}

func stratumCenter(estimatedTokens, strata, stratum int) int {
	return int((int64(2*stratum+1) * int64(estimatedTokens)) / int64(2*strata))
}

func shareAssignment(reference corpusShareRef) string {
	prefix := shareAPrefix
	if reference.Share.Kind == "b" {
		prefix = shareBPrefix
	}
	return prefix + reference.KeyID + "=" + reference.Share.Value
}

func qualificationPrompt(fixture corpusFixture) string {
	var prompt strings.Builder
	prompt.Grow(len(fixture.Text) + 1024)
	prompt.WriteString(fixture.Text)
	prompt.WriteString("\nQUALIFICATION REQUEST\n")
	prompt.WriteString("The corpus above contains exactly ")
	prompt.WriteString(strconv.Itoa(len(fixture.Keys)))
	prompt.WriteString(" opaque logical keys. Each key has one literal LCQA_A_ assignment in the first half and one literal LCQA_B_ assignment in the second half. Return exactly one JSON object and nothing else, in this shape: {\"keys\":{\"<logical-key-id>\":{\"a\":\"<literal-a-value>\",\"b\":\"<literal-b-value>\"}}}. The keys object must contain every logical key exactly once, and every key object must contain exactly the lowercase fields a and b with their literal assigned values. Do not recompute values. Do not use Markdown, code fences, comments, or explanation.")
	return prompt.String()
}

func decodeChatCompletion(body []byte) (chatCompletionResponse, error) {
	var response chatCompletionResponse
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&response); err != nil {
		return chatCompletionResponse{}, err
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return chatCompletionResponse{}, err
	}
	if len(response.Choices) != 1 || strings.TrimSpace(response.Choices[0].Message.Content) == "" {
		return chatCompletionResponse{}, errors.New("chat completion contains no single assistant message")
	}
	return response, nil
}

func gradeQualificationOutput(content string, fixture corpusFixture) (recallMetrics, bool, error) {
	metrics := emptyRecallMetrics(fixture)
	returned, err := decodeQualificationOutput(content)
	if err != nil {
		return metrics, false, err
	}
	expectedIDs := make(map[string]struct{}, len(fixture.Keys))
	for _, key := range fixture.Keys {
		expectedIDs[key.ID] = struct{}{}
	}
	for keyID := range returned {
		if _, expected := expectedIDs[keyID]; !expected {
			return metrics, false, errors.New("qualification output contains an unexpected logical key")
		}
	}

	hitsByStratum := make([]bool, len(fixture.Shares))
	keyHits := 0
	for _, key := range fixture.Keys {
		actual, present := returned[key.ID]
		if !present {
			continue
		}
		aHit := actual.HasA && actual.A == key.A.Value
		bHit := actual.HasB && actual.B == key.B.Value
		if aHit {
			hitsByStratum[key.A.Stratum] = true
		}
		if bHit {
			hitsByStratum[key.B.Stratum] = true
		}
		if aHit && bHit {
			keyHits++
		}
	}
	metrics = recallMetricsForHits(fixture, hitsByStratum, keyHits)
	exact := metrics.ShareHits == metrics.ShareTotal &&
		metrics.LogicalKeyHits == metrics.LogicalKeyTotal &&
		len(returned) == len(fixture.Keys)
	return metrics, exact, nil
}

func decodeQualificationOutput(content string) (map[string]returnedShares, error) {
	decoder := json.NewDecoder(strings.NewReader(strings.TrimSpace(content)))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, errors.New("qualification output is not a JSON object")
	}
	if !decoder.More() {
		return nil, errors.New("qualification output has no keys object")
	}
	rawKey, err := decoder.Token()
	key, ok := rawKey.(string)
	if err != nil || !ok || key != "keys" {
		return nil, errors.New("qualification output must begin with the keys object")
	}
	keys, err := decodeUniqueKeyMap(decoder)
	if err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, errors.New("qualification output must contain exactly one top-level key")
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return nil, errors.New("qualification output object is not closed")
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return nil, err
	}
	return keys, nil
}

func decodeUniqueKeyMap(decoder *json.Decoder) (map[string]returnedShares, error) {
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, errors.New("keys is not an object")
	}
	keys := make(map[string]returnedShares)
	for decoder.More() {
		rawKey, err := decoder.Token()
		if err != nil {
			return nil, errors.New("logical key is invalid")
		}
		key, ok := rawKey.(string)
		if !ok || key == "" {
			return nil, errors.New("logical key is not a nonempty string")
		}
		if _, duplicate := keys[key]; duplicate {
			return nil, errors.New("logical key is duplicated")
		}
		shares, err := decodeSharePair(decoder)
		if err != nil {
			return nil, err
		}
		keys[key] = shares
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return nil, errors.New("keys object is not closed")
	}
	return keys, nil
}

func decodeSharePair(decoder *json.Decoder) (returnedShares, error) {
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return returnedShares{}, errors.New("logical key value is not an object")
	}
	var shares returnedShares
	for decoder.More() {
		rawField, err := decoder.Token()
		if err != nil {
			return returnedShares{}, errors.New("share field is invalid")
		}
		field, ok := rawField.(string)
		if !ok || (field != "a" && field != "b") {
			return returnedShares{}, errors.New("logical key contains an unexpected share field")
		}
		if (field == "a" && shares.HasA) || (field == "b" && shares.HasB) {
			return returnedShares{}, errors.New("share field is duplicated")
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return returnedShares{}, errors.New("share value is not a string")
		}
		if field == "a" {
			shares.A = value
			shares.HasA = true
		} else {
			shares.B = value
			shares.HasB = true
		}
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return returnedShares{}, errors.New("logical key object is not closed")
	}
	return shares, nil
}

func emptyRecallMetrics(fixture corpusFixture) recallMetrics {
	hits := make([]bool, len(fixture.Shares))
	return recallMetricsForHits(fixture, hits, 0)
}

func recallMetricsForHits(fixture corpusFixture, hitsByStratum []bool, keyHits int) recallMetrics {
	binCount := graderBinCount
	if len(fixture.Shares) < binCount {
		binCount = len(fixture.Shares)
	}
	metrics := recallMetrics{
		MarkerTotal:            len(fixture.Keys),
		MarkerHits:             keyHits,
		LogicalKeyTotal:        len(fixture.Keys),
		LogicalKeyHits:         keyHits,
		ShareTotal:             len(fixture.Shares),
		ShareATotal:            len(fixture.Keys),
		ShareBTotal:            len(fixture.Keys),
		StrataTotal:            len(fixture.Shares),
		PositionBinTotal:       binCount,
		PositionBinShareTotals: make([]int, binCount),
		PositionBinShareHits:   make([]int, binCount),
	}
	for _, reference := range fixture.Shares {
		share := reference.Share
		bin := positionBin(share.Position, fixture.EstimatedTokens, binCount)
		metrics.PositionBinShareTotals[bin]++
		region := positionRegion(share.Position, fixture.EstimatedTokens)
		switch region {
		case 0:
			metrics.HeadShareTotal++
		case 1:
			metrics.MiddleShareTotal++
		default:
			metrics.TailShareTotal++
		}
		if share.Stratum < 0 || share.Stratum >= len(hitsByStratum) || !hitsByStratum[share.Stratum] {
			continue
		}
		metrics.ShareHits++
		metrics.PositionBinShareHits[bin]++
		if share.Kind == "a" {
			metrics.ShareAHits++
		} else {
			metrics.ShareBHits++
		}
		switch region {
		case 0:
			metrics.HeadShareHits++
		case 1:
			metrics.MiddleShareHits++
		default:
			metrics.TailShareHits++
		}
	}
	for bin := 0; bin < binCount; bin++ {
		if metrics.PositionBinShareHits[bin] > 0 {
			metrics.PositionBinsWithAnyHit++
		}
		if metrics.PositionBinShareHits[bin] == metrics.PositionBinShareTotals[bin] {
			metrics.PositionBinsComplete++
		}
	}
	currentMissing := 0
	for stratum := 0; stratum < len(fixture.Shares); stratum++ {
		if stratum >= len(hitsByStratum) || !hitsByStratum[stratum] {
			currentMissing++
			if currentMissing > metrics.LongestMissingShareRun {
				metrics.LongestMissingShareRun = currentMissing
			}
		} else {
			currentMissing = 0
		}
	}
	return metrics
}

func positionBin(position, estimatedTokens, binCount int) int {
	if binCount <= 1 || estimatedTokens <= 1 {
		return 0
	}
	bin := int((int64(position) * int64(binCount)) / int64(estimatedTokens))
	if bin >= binCount {
		return binCount - 1
	}
	return bin
}

func positionRegion(position, estimatedTokens int) int {
	if estimatedTokens <= 1 {
		return 0
	}
	region := int((int64(position) * 3) / int64(estimatedTokens))
	if region > 2 {
		return 2
	}
	return region
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func readBounded(reader io.Reader, maximum int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maximum {
		return nil, errors.New("response body exceeds safety limit")
	}
	return body, nil
}

func parseToolsUsed(header string) ([]string, error) {
	tools := make([]string, 0)
	seen := make(map[string]struct{})
	for _, raw := range strings.Split(header, ",") {
		tool := strings.ToLower(strings.TrimSpace(raw))
		if tool == "" {
			continue
		}
		if !safeModelID(tool) {
			return nil, errors.New("tool name is unsafe")
		}
		if _, duplicate := seen[tool]; duplicate {
			continue
		}
		seen[tool] = struct{}{}
		tools = append(tools, tool)
	}
	sort.Strings(tools)
	return tools, nil
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func safeModelID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z':
		case char >= 'A' && char <= 'Z':
		case char >= '0' && char <= '9':
		case char == '-', char == '_', char == '.', char == ':':
		default:
			return false
		}
	}
	return true
}

func safeResolvedModel(value string) bool {
	return safeModelID(value) && !strings.EqualFold(value, "auto")
}

func safeSeed(value string) bool {
	if len(value) < minimumSeedLength || len(value) > maximumSeedLength {
		return false
	}
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z':
		case char >= 'A' && char <= 'Z':
		case char >= '0' && char <= '9':
		case char == '-', char == '_', char == '.', char == ':':
		default:
			return false
		}
	}
	return true
}

func safeFailureCode(err error, fallback string) string {
	var cfgErr *configurationError
	if errors.As(err, &cfgErr) {
		return cfgErr.code
	}
	return fallback
}

func writeReport(report qualificationReport) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(report)
}
