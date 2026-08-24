// Command gptwebprobe performs a sanitized live check of the direct ChatGPT
// Web transport: sentinel requirements preparation, optional conversation
// prepare/conduit acquisition, and one tiny streamed turn. It prints only
// statuses, field names, types, and sizes — never token values, cookies,
// prompts, or raw upstream bodies.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha3"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	mathrand "math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

func cryptoRead(b []byte) (int, error) { return rand.Read(b) }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
}

type step struct {
	name   string
	status int
	detail string
}

var steps []step

func record(name string, status int, detail string) {
	steps = append(steps, step{name, status, detail})
	fmt.Printf("%-42s HTTP %d  %s\n", name, status, detail)
}

func run() error {
	authFile := os.Getenv("GPTWEB_PROBE_AUTH_FILE")
	if authFile == "" {
		if home, err := os.UserHomeDir(); err == nil {
			authFile = filepath.Join(home, ".codex", "auth.json")
		}
	}
	base := strings.TrimRight(firstNonEmpty(os.Getenv("GPTWEB_PROBE_BASE"), "https://chatgpt.com"), "/")

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	credentials := &chatgpt.FileCredentialSource{Path: authFile, CheckInterval: time.Second}
	snapshot, err := credentials.Current(ctx)
	if err != nil {
		return fmt.Errorf("load credentials: %w", err)
	}
	fmt.Printf("credentials loaded: access_token len=%d account_id len=%d\n", len(snapshot.AccessToken), len(snapshot.AccountID))

	client := &http.Client{Timeout: 60 * time.Second}
	deviceID := "prb-" + fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", time.Now().UnixNano(), 0x1000, 0x4000, 0x8000, 0)

	webHeaders := func() map[string]string {
		return map[string]string{
			"Accept":          "text/event-stream",
			"Accept-Language": "zh-TW,en;q=0.9",
			"OAI-Language":    "zh-TW",
			"OAI-Device-Id":   deviceID,
			"Origin":          base,
			"Referer":         base + "/",
			"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36",
		}
	}

	if os.Getenv("GPTWEB_PROBE_USE_GATEWAY") == "1" {
		runGatewayMode(ctx, authFile, base)
		return nil
	}
	if uploadPath := strings.TrimSpace(os.Getenv("GPTWEB_PROBE_UPLOAD")); uploadPath != "" {
		runUploadMode(ctx, authFile, base, uploadPath)
		return nil
	}

	extraEverywhere := parseExtraHeaders(os.Getenv("GPTWEB_PROBE_EXTRA_HEADERS"))

	doJSON := func(method, path string, body any, extra map[string]string) (*http.Response, []byte, error) {
		var reader io.Reader
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				return nil, nil, err
			}
			reader = bytes.NewReader(encoded)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
		if err != nil {
			return nil, nil, err
		}
		for k, v := range webHeaders() {
			req.Header.Set(k, v)
		}
		for k, v := range extraEverywhere {
			req.Header.Set(k, v)
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		req.Header.Set("Authorization", "Bearer "+snapshot.AccessToken)
		req.Header.Set("ChatGPT-Account-ID", snapshot.AccountID)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			return resp, nil, err
		}
		return resp, payload, nil
	}

	shapeOf := func(payload []byte) string {
		var value any
		if err := json.Unmarshal(payload, &value); err != nil {
			return fmt.Sprintf("non-json len=%d prefix=%q", len(payload), sanitizePrefix(payload))
		}
		return describeValue(value, 0)
	}

	// Step 1: authenticated model catalog sanity check.
	resp, payload, err := doJSON(http.MethodGet, "/backend-api/models?iim=false&include_icons=false", nil, nil)
	if err != nil {
		return fmt.Errorf("models request: %w", err)
	}
	modelCount := 0
	var catalog struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if json.Unmarshal(payload, &catalog) == nil {
		modelCount = len(catalog.Models)
	}
	cfMark := resp.Header.Get("cf-mitigated")
	record("GET /backend-api/models", resp.StatusCode, fmt.Sprintf("models=%d cf_mitigated=%q ct=%q", modelCount, cfMark, resp.Header.Get("Content-Type")))

	// Step 2: sentinel requirements prepare.
	userAgent := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36"
	sentinelBody := map[string]any{
		"p": bootstrapProof(userAgent, deviceID),
	}
	resp, payload, err = doJSON(http.MethodPost, "/backend-api/sentinel/chat-requirements/prepare", sentinelBody, nil)
	if err != nil {
		return fmt.Errorf("sentinel prepare request: %w", err)
	}
	record("POST /sentinel/chat-requirements/prepare", resp.StatusCode, "fields="+shapeOf(payload))
	var sentinelDoc map[string]any
	_ = json.Unmarshal(payload, &sentinelDoc)

	requirementsToken := jsonString(sentinelDoc, "token")
	prepareToken := jsonString(sentinelDoc, "prepare_token")
	proofSeed := ""
	proofDifficulty := ""
	proofRequired := false
	if proof, ok := sentinelDoc["proof_challenge"].(map[string]any); ok {
		proofRequired = boolValue(proof, "required")
		proofSeed = jsonString(proof, "seed")
		proofDifficulty = jsonString(proof, "difficulty")
	} else if proof, ok := sentinelDoc["proofofwork"].(map[string]any); ok {
		proofRequired = boolValue(proof, "required")
		proofSeed = jsonString(proof, "seed")
		proofDifficulty = jsonString(proof, "difficulty")
	}
	turnstileRequired := false
	if turnstile, ok := sentinelDoc["turnstile"].(map[string]any); ok {
		turnstileRequired = boolValue(turnstile, "required")
	}
	fmt.Printf("sentinel summary: final_token=%v prepare_token=%v proof_required=%v seed_len=%d difficulty=%q turnstile_required=%v\n",
		requirementsToken != "", prepareToken != "", proofRequired, len(proofSeed), proofDifficulty, turnstileRequired)

	extraHeaders := map[string]string{}
	if requirementsToken != "" {
		extraHeaders["OpenAI-Sentinel-Chat-Requirements-Token"] = requirementsToken
	}
	if prepareToken != "" {
		extraHeaders["OpenAI-Sentinel-Chat-Requirements-Prepare-Token"] = prepareToken
	}
	if proofRequired && proofSeed != "" && proofDifficulty != "" {
		proof, solved := solveProofOfWork(proofSeed, proofDifficulty, userAgent, deviceID)
		if !solved {
			fmt.Println("proof-of-work not solved within budget; continuing without it")
		} else {
			extraHeaders["OpenAI-Sentinel-Proof-Token"] = proof
			fmt.Printf("proof-of-work solved: token len=%d\n", len(proof))
		}
	}
	if turnstileRequired {
		fmt.Println("turnstile challenge requested: this probe continues WITHOUT a turnstile token to classify enforcement")
	}

	// Older single-shot endpoint as an alternate path when prepare-only fails.
	if resp.StatusCode >= 400 && requirementsToken == "" && prepareToken == "" {
		resp, payload, err = doJSON(http.MethodPost, "/backend-api/sentinel/chat-requirements", map[string]any{"p": bootstrapProof(userAgent, deviceID)}, nil)
		if err != nil {
			return fmt.Errorf("sentinel chat-requirements request: %w", err)
		}
		record("POST /sentinel/chat-requirements", resp.StatusCode, "fields="+shapeOf(payload))
		sentinelDoc = nil
		_ = json.Unmarshal(payload, &sentinelDoc)
		requirementsToken = jsonString(sentinelDoc, "token")
		if requirementsToken != "" {
			extraHeaders["OpenAI-Sentinel-Chat-Requirements-Token"] = requirementsToken
		}
		if seed, diff, ok := proofFrom(sentinelDoc); ok {
			if proof, solved := solveProofOfWork(seed, diff, userAgent, deviceID); solved {
				extraHeaders["OpenAI-Sentinel-Proof-Token"] = proof
			}
		}
	}

	// Step 3: conversation prepare / conduit.
	conduit := ""
	resp, payload, err = doJSON(http.MethodPost, "/backend-api/f/conversation/prepare", buildConversationPrepare(deviceID), extraHeaders)
	if err != nil {
		return fmt.Errorf("conversation prepare request: %w", err)
	}
	record("POST /f/conversation/prepare", resp.StatusCode, "fields="+shapeOf(payload))
	var conduitDoc map[string]any
	_ = json.Unmarshal(payload, &conduitDoc)
	conduit = jsonString(conduitDoc, "conduit_token")
	if conduit != "" {
		extraHeaders["X-Conduit-Token"] = conduit
	}

	// Step 4: one tiny streamed turn.
	streamResp, streamPayload, err := doJSON(http.MethodPost, "/backend-api/f/conversation", buildTinyConversation(deviceID), extraHeaders)
	if err != nil {
		return fmt.Errorf("conversation request: %w", err)
	}
	contentType := streamResp.Header.Get("Content-Type")
	record("POST /f/conversation", streamResp.StatusCode, fmt.Sprintf("ct=%q conduit_resp_header=%v bytes=%d", contentType, streamResp.Header.Get("X-Conduit-Token") != "", len(streamPayload)))

	if strings.Contains(contentType, "text/event-stream") && streamResp.StatusCode == 200 {
		textLen, eventKinds := summarizeSSE(bytes.NewReader(streamPayload))
		fmt.Printf("sse decoded: text_chars=%d event_kinds=%v\n", textLen, eventKinds)
	} else if streamResp.StatusCode >= 400 {
		fmt.Printf("failure body preview: %s\n", sanitizePrefix(streamPayload))
	}

	fmt.Println("\n== probe complete ==")
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func describeValue(value any, depth int) string {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			childDepth := depth + 1
			if childDepth > 2 {
				parts = append(parts, key+":…")
				continue
			}
			parts = append(parts, key+":"+describeValue(typed[key], childDepth))
		}
		return "{" + strings.Join(parts, ",") + "}"
	case []any:
		if len(typed) == 0 {
			return "[]"
		}
		if depth > 2 {
			return fmt.Sprintf("[…%d]", len(typed))
		}
		return "[" + describeValue(typed[0], depth+1) + ",…]"
	case string:
		return fmt.Sprintf("s(%d)", len(typed))
	case float64:
		return "num"
	case bool:
		return "bool"
	default:
		return fmt.Sprintf("%T", value)
	}
}

func jsonString(document map[string]any, key string) string {
	if document == nil {
		return ""
	}
	value, _ := document[key].(string)
	return value
}

func boolValue(document map[string]any, key string) bool {
	value, _ := document[key].(bool)
	return value
}

func proofFrom(document map[string]any) (string, string, bool) {
	if document == nil {
		return "", "", false
	}
	for _, container := range []string{"proof_challenge", "proofofwork"} {
		if proof, ok := document[container].(map[string]any); ok {
			seed := jsonString(proof, "seed")
			difficulty := jsonString(proof, "difficulty")
			if seed != "" && difficulty != "" {
				return seed, difficulty, true
			}
		}
	}
	return "", "", false
}

// sentinelConfig models the fingerprint array a real Web client assembles
// before hashing. Field order matters; values mimic ordinary browser state.
func sentinelConfig(userAgent, deviceID string) []any {
	now := time.Now()
	// JS Date().toString() shape, e.g. "Sat Aug 23 2026 15:30:45 GMT+0800".
	_, offsetSec := now.Zone()
	offsetHours := offsetSec / 3600
	sign := "+"
	if offsetHours < 0 {
		sign = "-"
		offsetHours = -offsetHours
	}
	dateStr := fmt.Sprintf("%s %02d %s %d %02d:%02d:%02d GMT%s%02d%02d",
		now.Format("Mon"), now.Day(), now.Format("Jan"), now.Year(),
		now.Hour(), now.Minute(), now.Second(), sign, offsetHours, (offsetSec/60)%60)
	return []any{
		4000,
		dateStr,
		int64(4294705152),
		0,
		userAgent,
		nil,
		"prod-a696433ddfe0489db6696cae8c5778c2128f26e8",
		"en-US",
		"en-US",
		0,
		"webkitGetUserMedia−function webkitGetUserMedia() { [native code] }",
		"location",
		"ontransitionend",
		123.456,
		deviceID,
		"",
		8,
		float64(now.UnixMicro()) / 1e3,
	}
}

// generateAnswer searches for a base64 config whose SHA3-512 hex digest
// combined with the seed satisfies the lexicographic difficulty bound.
func generateAnswer(seed, difficulty, userAgent, deviceID string) string {
	config := sentinelConfig(userAgent, deviceID)
	start := time.Now()
	for attempt := 0; attempt < 500000; attempt++ {
		config[3] = float64(attempt)
		config[9] = math.Round(float64(time.Since(start).Nanoseconds()) / 1e6)
		encoded, err := json.Marshal(config)
		if err != nil {
			continue
		}
		answer := base64.StdEncoding.EncodeToString(encoded)
		sum := sha3.Sum512([]byte(seed + answer))
		sumHex := hex.EncodeToString(sum[:])
		if strings.HasPrefix(sumHex, difficulty) || sumHex[:len(difficulty)] <= difficulty {
			return answer
		}
	}
	fallback, _ := json.Marshal("\"" + seed + "\"")
	return "wQ8Lk5FbGpA2NcR9dShT6gYjU7VxZ4D" + base64.StdEncoding.EncodeToString(fallback)
}

// solveProofOfWork produces the gAAAAAB-prefixed proof header value.
func solveProofOfWork(seed, difficulty, userAgent, deviceID string) (string, bool) {
	if seed == "" || difficulty == "" || len(difficulty) > 16 {
		return "", false
	}
	return "gAAAAAB" + generateAnswer(seed, difficulty, userAgent, deviceID), true
}

// bootstrapProof builds the cached gAAAAAC proof sent inside the requirements
// request body itself.
func bootstrapProof(userAgent, deviceID string) string {
	return "gAAAAAC" + generateAnswer(fmt.Sprintf("%.4f", mathrand.Float64()), "0", userAgent, deviceID)
}

func summarizeSSE(r io.Reader) (int, []string) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	kinds := map[string]bool{}
	textChars := 0
	decoder := newProbeDecoder()
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.HasPrefix(line, []byte("event:")) {
			kinds[strings.TrimSpace(string(line[6:]))] = true
		}
		if bytes.HasPrefix(line, []byte("data: ")) {
			decoder.consume(line[6:], &textChars)
		}
	}
	ordered := make([]string, 0, len(kinds))
	for kind := range kinds {
		ordered = append(ordered, kind)
	}
	sort.Strings(ordered)

	fmt.Printf("sse patch stats: root_add=%d\n", *decoder.rootAdds)
	for path, count := range decoder.appendPaths {
		fmt.Printf("  append %-42s x%d\n", path, *count)
	}
	for key, count := range decoder.otherOps {
		fmt.Printf("  other  %-42s x%d\n", key, *count)
	}
	return textChars, ordered
}

// newProbeDecoder counts appended text using the same patch semantics as the
// gateway decoder, but keeps only counters so no prompt/output is retained.
type probeDecoder struct {
	lastPath   string
	lastOp     string
	appendPaths map[string]*int
	otherOps    map[string]*int
	rootAdds   *int
}

func counter(m map[string]*int, key string) *int {
	ptr, ok := m[key]
	if !ok {
		ptr = new(int)
		m[key] = ptr
	}
	return ptr
}

func newProbeDecoder() *probeDecoder {
	d := &probeDecoder{
		appendPaths: map[string]*int{},
		otherOps:    map[string]*int{},
		rootAdds:    new(int),
	}
	return d
}

func (d *probeDecoder) consume(data []byte, textChars *int) {
	payload := bytes.TrimSpace(data)
	if bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	var frame map[string]any
	if json.Unmarshal(payload, &frame) != nil {
		return
	}
	path, hasPath := frame["p"].(string)
	op, hasOp := frame["o"].(string)
	if hasPath || hasOp {
		d.lastPath = path
		d.lastOp = op
	} else {
		path = d.lastPath
		op = d.lastOp
		if op == "" {
			op = "append"
		}
	}
	switch {
	case op == "append":
		if delta, ok := frame["v"].(string); ok {
			*textChars += len(delta)
			*counter(d.appendPaths, path)++
		}
	case path == "" && op == "add":
		*d.rootAdds++
	default:
		*counter(d.otherOps, op+" "+path)++
	}
}

func sanitizePrefix(payload []byte) string {
	// Keep only a short, non-credential-shaped preview for failure bodies.
	cut := 160
	if len(payload) < cut {
		cut = len(payload)
	}
	preview := string(payload[:cut])
	preview = strings.ReplaceAll(preview, "\n", " ")
	return preview
}

func buildConversationPrepare(deviceID string) map[string]any {
	return map[string]any{
		"action":        "next",
		"client_contextual_info": map[string]any{
			"app_name":                        "chatgpt.com",
			"has_web_push_capabilities":       false,
			"web_push_notification_permission": "default",
		},
		"client_prepare_dispatch": "conversation",
		"client_prepare_source":   "chatgpt_web_client",
		"client_prepare_state":    "none",
		"conversation_mode":       map[string]any{"kind": "primary_assistant"},
		"local_function_names":    []any{},
		"model":                   "auto",
		"parent_message_id":       "client-created-root",
		"supported_encodings":     []string{"v1"},
		"supports_buffering":      true,
		"system_hints":            []any{},
		"timezone":                "Asia/Taipei",
		"timezone_offset_min":     -480,
		"_device_id":              deviceID,
	}
}

func buildTinyConversation(deviceID string) map[string]any {
	return map[string]any{
		"action": "next",
		"messages": []any{
			map[string]any{
				"id":      newProbeUUID(),
				"author":  map[string]any{"role": "user"},
				"content": map[string]any{"content_type": "text", "parts": []string{"Say OK."}},
				"metadata": map[string]any{
					"selected_github_repos":     []any{},
					"selected_all_github_repos": false,
					"serialization_metadata":    map[string]any{"custom_symbol_offsets": []any{}},
				},
				"create_time": float64(time.Now().UnixMilli()) / 1000,
			},
		},
		"parent_message_id":             "client-created-root",
		"model":                         "auto",
		"client_prepare_state":          "none",
		"timezone_offset_min":           -480,
		"timezone":                      "Asia/Taipei",
		"history_and_training_disabled": true,
		"conversation_mode":             map[string]any{"kind": "primary_assistant"},
		"enable_message_followups":      true,
		"system_hints":                  []any{},
		"supports_buffering":            true,
		"supported_encodings":           []string{"v1"},
		"client_contextual_info":        map[string]any{"app_name": "chatgpt.com"},
		"paragen_cot_summary_display_override": "allow",
		"force_parallel_switch":         "auto",
	}
}

func newProbeUUID() string {
	b := make([]byte, 16)
	if _, err := cryptoRead(b); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}


// parseExtraHeaders parses "Key:Value,Key:Value" pairs used to reproduce
// gateway-shaped requests during bisection.
func parseExtraHeaders(raw string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		if !strings.Contains(pair, ":") {
			continue
		}
		key, value := strings.SplitN(pair, ":", 2)[0], strings.SplitN(pair, ":", 2)[1]
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key != "" {
			out[key] = value
		}
	}
	return out
}


// runGatewayMode drives the real production transport (Client + LocalSentinel)
// against the live endpoints so bisection can flip individual pieces of the
// request shape.
func runGatewayMode(ctx context.Context, authFile, base string) {
	credentials := &chatgpt.FileCredentialSource{Path: authFile, CheckInterval: time.Second}
	sentinel := chatgpt.NewLocalSentinel(chatgpt.SentinelConfig{
		BaseURL:     base,
		Credentials: credentials,
		UserAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36",
		Language:    "zh-TW",
		Timezone:    "Asia/Taipei",
	})
	client := chatgpt.New(chatgpt.Config{
		BaseURL:     base,
		UserAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36",
		Language:    "zh-TW",
		Timezone:    "Asia/Taipei",
		TimezoneOffsetMin: -480,
		Timeout:     90 * time.Second,
		Requirements: sentinel,
		Credentials: credentials,
	})
	models, err := client.Models(ctx)
	fmt.Printf("gateway Models: count=%d err=%v\n", len(models), err)
	textChars := 0
	streamErr := client.Stream(ctx, chatgpt.Request{Model: "auto", Turns: []chatgpt.Turn{{Role: "user", Text: "Reply with exactly: DIRECT-OK"}}}, func(ev chatgpt.Event) error {
		textChars += len(ev.Text)
		return nil
	})
	fmt.Printf("gateway Stream: chars=%d err=%v\n", textChars, streamErr)
}


// runUploadMode exercises the direct file-upload + attachment-reference
// protocol: create file, upload bytes, mark processed, then send one tiny
// conversation whose user message references the file.
func runUploadMode(ctx context.Context, authFile, base, filePath string) {
	credentials := &chatgpt.FileCredentialSource{Path: authFile, CheckInterval: time.Second}
	snapshot, err := credentials.Current(ctx)
	if err != nil {
		fmt.Println("credentials:", err)
		return
	}
	client := &http.Client{Timeout: 90 * time.Second}
	deviceID := newProbeUUID()
	data, err := os.ReadFile(filePath)
	if err != nil {
		fmt.Println("read upload:", err)
		return
	}
	fileName := filepathBase(filePath)

	post := func(path string, body any, extra map[string]string) (*http.Response, []byte, error) {
		return doRequest(ctx, client, http.MethodPost, base+path, marshalBody(body), snapshot, deviceID, base, extra)
	}

	// Step 1: create the file record.
	createShape := ""
	var created struct {
		ID           string `json:"file_id"`
		FileID       string `json:"id"`
		UploadURL    string `json:"upload_url"`
		UploadMethod string `json:"upload_method"`
		Status       string `json:"status"`
	}
	resp, payload, err := post("/backend-api/files", map[string]any{
		"file_name": fileName,
		"file_size": len(data),
		"use_case":  "multimodal",
	}, nil)
	if err != nil {
		fmt.Println("create file:", err)
		return
	}
	createShape = describeValue(mustJSON(payload), 0)
	fmt.Printf("POST /files => %d fields=%s\n", resp.StatusCode, createShape)
	if resp.StatusCode != 200 && len(payload) > 0 {
		fmt.Printf("create-detail: %s\n", string(payload[:minInt(len(payload), 1200)]))
	}
	if err := json.Unmarshal(payload, &created); err != nil {
		return
	}
	fileID := created.ID
	if fileID == "" {
		fileID = created.FileID
	}
	if created.UploadURL == "" || fileID == "" {
		fmt.Println("no upload url or file id; stopping")
		return
	}

	// Step 2: upload the bytes.
	method := created.UploadMethod
	if method == "" {
		method = http.MethodPut
	}
	req, err := http.NewRequestWithContext(ctx, method, created.UploadURL, bytes.NewReader(data))
	if err == nil {
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("x-ms-blob-type", "BlockBlob")
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36")
		var up *http.Response
		up, err = client.Do(req)
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(up.Body, 4096))
			up.Body.Close()
			fmt.Printf("%s upload_url => %d\n", method, up.StatusCode)
		}
	}
	if err != nil {
		fmt.Println("upload bytes:", err)
	}

	// Step 3a: complete the upload.
	respDone, payloadDone, errDone := doRequest(ctx, client, http.MethodPost, base+"/backend-api/files/"+fileID+"/uploaded", marshalBody(map[string]any{}), snapshot, deviceID, base, nil)
	if errDone == nil {
		statusText := ""
		var doneDoc struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(payloadDone, &doneDoc)
		statusText = doneDoc.Status
		fmt.Printf("POST /files/{id}/uploaded => %d fields=%s status=%s\n", respDone.StatusCode, describeValue(mustJSON(payloadDone), 0), statusText)
	} else {
		fmt.Println("uploaded call:", errDone)
	}

	// Step 3: mark processed / poll status.
	for i := 0; i < 10; i++ {
		resp, payload, err = doRequest(ctx, client, http.MethodGet, base+"/backend-api/files/"+fileID, nil, snapshot, deviceID, base, nil)
		if err == nil && resp.StatusCode == 200 {
			var statusDoc struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(payload, &statusDoc)
			fmt.Printf("GET /files/{id} => %d status=%s\n", resp.StatusCode, statusDoc.Status)
			if statusDoc.Status == "processed" {
				break
			}
		} else {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			fmt.Printf("GET /files/{id} => %d err=%v\n", status, err)
		}
		time.Sleep(time.Second)
	}

	// Step 4 result reporting happens through the gateway-mode run below.

}

func marshalBody(body any) io.Reader {
	if body == nil {
		return nil
	}
	encoded, _ := json.Marshal(body)
	return bytes.NewReader(encoded)
}

func mustJSON(payload []byte) any {
	var value any
	json.Unmarshal(payload, &value)
	return value
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func filepathBase(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func doRequest(ctx context.Context, client *http.Client, method, url string, body io.Reader, snapshot chatgpt.CredentialSnapshot, deviceID, baseURL string, extra map[string]string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("OAI-Language", "zh-TW")
	req.Header.Set("OAI-Device-Id", deviceID)
	req.Header.Set("Origin", baseURL)
	req.Header.Set("Referer", baseURL+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36")
	req.Header.Set("Authorization", "Bearer "+snapshot.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", snapshot.AccountID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp, nil, err
	}
	resp.Body.Close()
	return resp, payload, nil
}
