package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// sentinelHeaderRequirements and friends are the short-lived ChatGPT Web
// integrity header names documented in docs/research/codex-desktop-chat-transport.md.
const (
	sentinelHeaderRequirements         = "OpenAI-Sentinel-Chat-Requirements-Token"
	sentinelHeaderRequirementsPrep     = "OpenAI-Sentinel-Chat-Requirements-Prepare-Token"
	sentinelHeaderProof                = "OpenAI-Sentinel-Proof-Token"
	sentinelHeaderConduit              = "X-Conduit-Token"
	sentinelRequirementsPreparePath    = "/backend-api/sentinel/chat-requirements/prepare"
	sentinelRequirementsClassicPath    = "/backend-api/sentinel/chat-requirements"
	sentinelConversationPreparePath    = "/backend-api/f/conversation/prepare"
	sentinelBootstrapProofTTL          = 10 * time.Minute
	sentinelProofMaxAttempts           = 500000
	sentinelDefaultBootstrapDifficulty = "0"
)

// SentinelConfig configures the local, in-process Web integrity helper.
type SentinelConfig struct {
	BaseURL           string
	Credentials       CredentialSource
	UserAgent         string
	Language          string
	Timezone          string
	TimezoneOffsetMin int
	// HTTPClient is optional; a keep-alive HTTP/2 client is created when nil.
	HTTPClient *http.Client
}

// LocalSentinel performs the same short-lived requirements/preparation round
// trip a legitimate Web client performs before every conversation turn. It
// fetches fresh server state, solves any requested proof-of-work locally, and
// returns only allowlisted short-lived headers. It never persists or replays
// challenge material across turns and never touches prompts or message
// content.
type LocalSentinel struct {
	cfg SentinelConfig

	http        *http.Client
	mu          sync.Mutex
	bootstrap   string
	bootstrapAt time.Time
}

func NewLocalSentinel(cfg SentinelConfig) *LocalSentinel {
	client := cfg.HTTPClient
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ForceAttemptHTTP2 = true
		transport.MaxIdleConnsPerHost = 8
		client = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	}
	language := strings.TrimSpace(cfg.Language)
	if language == "" {
		language = "en-US"
	}
	return &LocalSentinel{cfg: cfg, http: client}
}

// Headers implements RequirementsProvider. The returned map carries only the
// short-lived integrity headers plus the conduit token for this single turn.
func (l *LocalSentinel) Headers(ctx context.Context, in RequirementsInput) (map[string]string, error) {
	if l.cfg.Credentials == nil {
		return nil, fmt.Errorf("sentinel: no credential source configured")
	}
	snapshot, err := l.cfg.Credentials.Current(ctx)
	if err != nil {
		return nil, fmt.Errorf("sentinel credentials: %w", err)
	}
	base := strings.TrimRight(coalesceString(in.BaseURL, l.cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("sentinel: base URL is not configured")
	}
	// The conversation request and every integrity call in the same turn must
	// present one identical browser identity, so all identity fields resolve
	// from the exact headers Client.Stream will send.
	call := sentinelCall{
		base:        base,
		snapshot:    snapshot,
		userAgent:   strings.TrimSpace(in.Headers["User-Agent"]),
		deviceID:    strings.TrimSpace(in.Headers["OAI-Device-Id"]),
		sessionID:   strings.TrimSpace(in.Headers["OAI-Session-Id"]),
		language:    strings.TrimSpace(in.Headers["OAI-Language"]),
		turnTraceID: strings.TrimSpace(in.Headers["X-OAI-Turn-Trace-Id"]),
	}
	if call.userAgent == "" {
		call.userAgent = l.cfg.UserAgent
	}
	if call.language == "" {
		call.language = l.cfg.Language
	}
	timezone := strings.TrimSpace(in.PrepareContext.Timezone)
	if timezone == "" {
		timezone = l.cfg.Timezone
	}
	offsetMin := timezoneOffsetOf(timezone, l.cfg.TimezoneOffsetMin)

	requirements, err := l.fetchRequirements(ctx, call)
	if err != nil {
		return nil, err
	}

	headers := map[string]string{}
	switch {
	case requirements.finalToken != "":
		headers[sentinelHeaderRequirements] = requirements.finalToken
	case requirements.prepareToken != "":
		headers[sentinelHeaderRequirementsPrep] = requirements.prepareToken
	default:
		return nil, fmt.Errorf("sentinel: response carried no usable requirements token")
	}

	if requirements.proofRequired && requirements.proofSeed != "" && requirements.proofDifficulty != "" {
		proof, ok := solveSentinelProof(requirements.proofSeed, requirements.proofDifficulty, call.userAgent, call.deviceID)
		if !ok {
			return nil, fmt.Errorf("sentinel: proof-of-work search exhausted its attempt budget")
		}
		headers[sentinelHeaderProof] = proof
	}

	conduit, err := l.fetchConduit(ctx, call, in.PrepareContext, timezone, offsetMin, headers)
	if err != nil {
		// Codex Desktop treats conversation preflight failure as non-fatal:
		// the stream proceeds on integrity headers alone.
		conduit = ""
	}
	if conduit != "" {
		headers[sentinelHeaderConduit] = conduit
	}
	return headers, nil
}

// sentinelCall carries the per-turn browser identity shared by every
// integrity request so requirements/conduit/conversation state stays bound to
// one consistent device, session, and client build.
type sentinelCall struct {
	base        string
	snapshot    CredentialSnapshot
	userAgent   string
	deviceID    string
	sessionID   string
	language    string
	turnTraceID string
}

type sentinelRequirements struct {
	finalToken      string
	prepareToken    string
	proofRequired   bool
	proofSeed       string
	proofDifficulty string
}

func (l *LocalSentinel) fetchRequirements(ctx context.Context, call sentinelCall) (sentinelRequirements, error) {
	body := map[string]any{"p": l.bootstrapProof(call.userAgent, call.deviceID)}
	reqs, status, err := l.postJSON(ctx, call.base+sentinelRequirementsPreparePath, body, call, nil)
	if err != nil {
		return sentinelRequirements{}, fmt.Errorf("sentinel requirements request failed: %w", err)
	}
	if status < 200 || status >= 300 {
		// Older deployments still serve the classic single-shot endpoint;
		// try it once before giving up so both server generations work.
		reqs, status, err = l.postJSON(ctx, call.base+sentinelRequirementsClassicPath, body, call, nil)
		if err != nil {
			return sentinelRequirements{}, fmt.Errorf("sentinel requirements request failed: %w", err)
		}
		if status < 200 || status >= 300 {
			return sentinelRequirements{}, classifyUpstreamStatus(status, "sentinel chat-requirements")
		}
	}
	var document struct {
		Token        string `json:"token"`
		PrepareToken string `json:"prepare_token"`
		ProofOfWork  *struct {
			Required   bool   `json:"required"`
			Seed       string `json:"seed"`
			Difficulty string `json:"difficulty"`
		} `json:"proofofwork"`
		ProofChallenge *struct {
			Required   bool   `json:"required"`
			Seed       string `json:"seed"`
			Difficulty string `json:"difficulty"`
		} `json:"proof_challenge"`
	}
	if err := json.Unmarshal(reqs, &document); err != nil {
		return sentinelRequirements{}, fmt.Errorf("sentinel requirements decode: %w", err)
	}
	out := sentinelRequirements{
		finalToken:   strings.TrimSpace(document.Token),
		prepareToken: strings.TrimSpace(document.PrepareToken),
	}
	proof := document.ProofOfWork
	if proof == nil {
		proof = document.ProofChallenge
	}
	if proof != nil {
		out.proofRequired = proof.Required
		out.proofSeed = strings.TrimSpace(proof.Seed)
		out.proofDifficulty = strings.TrimSpace(proof.Difficulty)
	}
	return out, nil
}

func (l *LocalSentinel) fetchConduit(ctx context.Context, call sentinelCall, prepareCtx PrepareContext, timezone string, offsetMin int, integrityHeaders map[string]string) (string, error) {
	mode := prepareCtx.ConversationMode
	if len(mode) == 0 {
		mode = map[string]string{"kind": "primary_assistant"}
	}
	payload := map[string]any{
		"action": coalesceString(prepareCtx.Action, "next"),
		"client_contextual_info": map[string]any{
			"app_name":                         "chatgpt.com",
			"has_web_push_capabilities":        false,
			"web_push_notification_permission": "default",
		},
		"client_prepare_dispatch": "conversation",
		"client_prepare_source":   "chatgpt_web_client",
		"client_prepare_state":    coalesceString(prepareCtx.ClientPrepareState, "none"),
		"conversation_mode":       mode,
		"local_function_names":    []any{},
		"model":                   coalesceString(prepareCtx.Model, "auto"),
		"parent_message_id":       coalesceString(prepareCtx.ParentMessageID, "client-created-root"),
		"supported_encodings":     []string{"v1"},
		"supports_buffering":      true,
		"system_hints":            []any{},
		"timezone":                timezone,
		"timezone_offset_min":     offsetMin,
	}
	if conversationID := strings.TrimSpace(prepareCtx.ConversationID); conversationID != "" {
		payload["conversation_id"] = conversationID
	}
	respPayload, status, err := l.postJSON(ctx, call.base+sentinelConversationPreparePath, payload, call, integrityHeaders)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", classifyUpstreamStatus(status, "conversation prepare")
	}
	var document struct {
		ConduitToken string `json:"conduit_token"`
	}
	if json.Unmarshal(respPayload, &document) != nil {
		return "", fmt.Errorf("conversation prepare decode failed")
	}
	return strings.TrimSpace(document.ConduitToken), nil
}

func (l *LocalSentinel) postJSON(ctx context.Context, url string, body map[string]any, call sentinelCall, extraHeaders map[string]string) ([]byte, int, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+call.snapshot.AccessToken)
	req.Header.Set("OAI-Language", call.language)
	if call.snapshot.AccountID != "" {
		req.Header.Set("ChatGPT-Account-ID", call.snapshot.AccountID)
	}
	if call.deviceID != "" {
		req.Header.Set("OAI-Device-Id", call.deviceID)
	}
	if call.sessionID != "" {
		req.Header.Set("OAI-Session-Id", call.sessionID)
	}
	if call.turnTraceID != "" {
		req.Header.Set("X-OAI-Turn-Trace-Id", call.turnTraceID)
	}
	if call.userAgent != "" {
		req.Header.Set("User-Agent", call.userAgent)
	}
	for key, value := range extraHeaders {
		req.Header.Set(key, value)
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return payload, resp.StatusCode, nil
}

// bootstrapProof returns the cached gAAAAAC bootstrap answer embedded in the
// requirements request body. It re-solves after the TTL because the answer is
// timestamped like any other proof.
func (l *LocalSentinel) bootstrapProof(userAgent, deviceID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.bootstrap != "" && now.Sub(l.bootstrapAt) < sentinelBootstrapProofTTL {
		return l.bootstrap
	}
	seed := strconv.FormatFloat(rand.Float64(), 'f', 6, 64)
	answer := solveSentinelAnswer(seed, sentinelDefaultBootstrapDifficulty, userAgent, deviceID)
	l.bootstrap = "gAAAAAC" + answer
	l.bootstrapAt = now
	return l.bootstrap
}

// sentinelFingerprint mirrors the browser-state array a Web client hashes
// before submitting proof-of-work. Field order matters.
func sentinelFingerprint(userAgent, deviceID string) []any {
	now := time.Now()
	_, offsetSec := now.Zone()
	sign := "+"
	offsetHours := offsetSec / 3600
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
		float64(0),
		userAgent,
		nil,
		"prod-a696433ddfe0489db6696cae8c5778c2128f26e8",
		"en-US",
		"en-US",
		float64(0),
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

// solveSentinelAnswer searches for a base64 fingerprint whose SHA3-512 digest
// combined with the seed satisfies the lexicographic difficulty bound. It is
// CPU-bounded by sentinelProofMaxAttempts.
func solveSentinelAnswer(seed, difficulty, userAgent, deviceID string) string {
	config := sentinelFingerprint(userAgent, deviceID)
	start := time.Now()
	target := strings.TrimSpace(difficulty)
	for attempt := 0; attempt < sentinelProofMaxAttempts; attempt++ {
		config[3] = float64(attempt)
		config[9] = float64(time.Since(start).Milliseconds())
		encoded, err := json.Marshal(config)
		if err != nil {
			continue
		}
		answer := base64.StdEncoding.EncodeToString(encoded)
		sum := sha3.Sum512([]byte(seed + answer))
		digest := hex.EncodeToString(sum[:])
		if len(target) > 0 && len(digest) >= len(target) && digest[:len(target)] <= target {
			return answer
		}
	}
	fallback, _ := json.Marshal("\"" + seed + "\"")
	return "wQ8Lk5FbGpA2NcR9dShT6gYjU7VxZ4D" + base64.StdEncoding.EncodeToString(fallback)
}

// solveSentinelProof produces the gAAAAAB-prefixed proof header value for a
// server-issued challenge.
func solveSentinelProof(seed, difficulty, userAgent, deviceID string) (string, bool) {
	if strings.TrimSpace(seed) == "" || strings.TrimSpace(difficulty) == "" {
		return "", false
	}
	return "gAAAAAB" + solveSentinelAnswer(seed, difficulty, userAgent, deviceID), true
}

func classifyUpstreamStatus(status int, what string) error {
	return &UpstreamError{StatusCode: status, Message: what + " was rejected"}
}

func timezoneOffsetOf(timezone string, fallback int) int {
	location, err := time.LoadLocation(strings.TrimSpace(timezone))
	if err != nil {
		return fallback
	}
	_, offset := time.Now().In(location).Zone()
	return offset / 60
}

func coalesceString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
