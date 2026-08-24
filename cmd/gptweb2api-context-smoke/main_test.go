package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fixtureSeed = "fixture-seed-anti-rag-v2"

func TestRunQualificationAgainstSmallFixture(t *testing.T) {
	const (
		apiKey               = "fixture-secret-api-key"
		conversationSecret   = "fixture-conversation-secret"
		modelResponseSecret  = "fixture-model-response-secret"
		requestedModel       = "auto"
		resolvedModel        = "fixture-model-resolved"
		contextModel         = "fixture-context-model"
		estimatedTokenTarget = 8_192
		markerCount          = 32
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "wrong route", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		var request chatCompletionRequest
		if err := json.Unmarshal(body, &request); err != nil || request.Model != requestedModel || len(request.Messages) != 1 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		keys := keysFromPrompt(request.Messages[0].Content)
		if len(keys) != markerCount || !allPairsComplete(keys) {
			http.Error(w, "missing fixture shares", http.StatusBadRequest)
			return
		}
		content := marshalQualificationOutput(t, keys)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-GPTWeb-Resolved-Model", resolvedModel)
		w.Header().Set("X-GPTWeb-Context-Mode", "file-input")
		w.Header().Set("X-GPTWeb-Context-Model", contextModel)
		w.Header().Set("X-GPTWeb-Context-Input-Bytes", "100000")
		w.Header().Set("X-GPTWeb-Context-Document-Bytes", "101000")
		w.Header().Set("X-GPTWeb-Context-Parts", "1")
		w.Header().Set("X-GPTWeb-Tools-Used", "python, browser, python")
		w.Header().Set("X-GPTWeb-Conversation-ID", conversationSecret)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":           requestedModel,
			"conversation_id": conversationSecret,
			"ignored":         modelResponseSecret,
			"choices": []any{map[string]any{
				"message": map[string]any{"content": content},
			}},
		})
	}))
	defer server.Close()

	cfg := configuration{
		BaseURL:         server.URL,
		APIKey:          apiKey,
		Model:           requestedModel,
		Seed:            fixtureSeed,
		SeedSource:      "environment",
		EstimatedTokens: estimatedTokenTarget,
		MarkerCount:     markerCount,
		RequirePython:   true,
		Timeout:         5 * time.Second,
	}
	report := runQualification(context.Background(), cfg, server.Client())
	if !report.Success || report.Status != "passed" {
		t.Fatalf("report=%#v", report)
	}
	if report.LogicalKeyHits != markerCount || report.LogicalKeyTotal != markerCount ||
		report.ShareHits != markerCount*2 || report.ShareTotal != markerCount*2 {
		t.Fatalf("recall keys=%d/%d shares=%d/%d", report.LogicalKeyHits, report.LogicalKeyTotal, report.ShareHits, report.ShareTotal)
	}
	if report.MarkerHits != markerCount || report.MarkerTotal != markerCount {
		t.Fatalf("compatibility markers=%d/%d", report.MarkerHits, report.MarkerTotal)
	}
	if report.ShareAHits != markerCount || report.ShareBHits != markerCount || report.LongestMissingShareRun != 0 {
		t.Fatalf("share metrics=%#v", report.recallMetrics)
	}
	if report.PositionBinTotal != graderBinCount || report.PositionBinsComplete != graderBinCount ||
		report.PositionBinsWithAnyHit != graderBinCount {
		t.Fatalf("bin metrics=%#v", report.recallMetrics)
	}
	if report.HeadShareHits != report.HeadShareTotal || report.MiddleShareHits != report.MiddleShareTotal ||
		report.TailShareHits != report.TailShareTotal {
		t.Fatalf("region metrics=%#v", report.recallMetrics)
	}
	if report.ResolvedModel != resolvedModel || report.RequestedModel != requestedModel || report.ContextModel != contextModel {
		t.Fatalf("models requested=%q resolved=%q context=%q", report.RequestedModel, report.ResolvedModel, report.ContextModel)
	}
	if !report.PythonToolRequired || strings.Join(report.ToolsUsed, ",") != "browser,python" {
		t.Fatalf("tools required=%v used=%#v", report.PythonToolRequired, report.ToolsUsed)
	}
	if report.EstimatedTokens != estimatedTokenTarget || report.EstimatedTokensExact {
		t.Fatalf("token estimate=%d exact=%v", report.EstimatedTokens, report.EstimatedTokensExact)
	}
	if report.CorpusSHA256 == "" || report.CorpusBytes == 0 || report.HTTPStatus != http.StatusOK {
		t.Fatalf("incomplete report=%#v", report)
	}
	if report.ContextMode != "file-input" || report.ContextParts != 1 || report.ContextInputBytes != 100000 || report.ContextDocumentBytes != 101000 {
		t.Fatalf("context transport=%#v", report)
	}

	fixture, err := buildCorpus(estimatedTokenTarget, markerCount, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var wireReport map[string]any
	if err := json.Unmarshal(encoded, &wireReport); err != nil {
		t.Fatal(err)
	}
	if wireReport["share_total"] != float64(markerCount*2) || wireReport["logical_key_total"] != float64(markerCount) {
		t.Fatalf("wire report omitted recall metrics: %s", encoded)
	}
	for _, forbidden := range []string{apiKey, conversationSecret, modelResponseSecret, fixture.Keys[0].A.Value, "QUALIFICATION REQUEST"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("safe report contains forbidden value %q: %s", forbidden, encoded)
		}
	}
}

func TestDefaultWorkloadShape(t *testing.T) {
	t.Setenv("GPTWEB_CONTEXT_SMOKE_MODEL", "fixture-model")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_ESTIMATED_TOKENS", "")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_MARKERS", "")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_SEED", fixtureSeed)
	t.Setenv("GPTWEB_CONTEXT_SMOKE_TIMEOUT_SECONDS", "")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_REQUIRE_PYTHON_TOOL", "")
	cfg, err := loadConfiguration()
	if err != nil {
		t.Fatal(err)
	}
	report := baseReport(cfg)
	if cfg.MarkerCount != 256 || report.LogicalKeyTotal != 256 || report.ShareTotal != 512 || report.StrataTotal != 512 {
		t.Fatalf("default workload cfg=%#v metrics=%#v", cfg, report.recallMetrics)
	}
	fixture := mustCorpus(t, cfg.EstimatedTokens, cfg.MarkerCount, cfg.Seed)
	if fixture.EstimatedTokens != 1_000_000 || len(fixture.Keys) != 256 || len(fixture.Shares) != 512 || fixture.SHA256 == "" {
		t.Fatalf("default corpus tokens=%d keys=%d shares=%d sha=%q", fixture.EstimatedTokens, len(fixture.Keys), len(fixture.Shares), fixture.SHA256)
	}
}

func TestRunQualificationReportsRecallMismatchWithoutResponseContent(t *testing.T) {
	const responseSecret = "do-not-copy-model-output"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request chatCompletionRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		keys := keysFromPrompt(request.Messages[0].Content)
		for keyID, pair := range keys {
			pair.A = responseSecret
			pair.HasA = true
			keys[keyID] = pair
			break
		}
		content := marshalQualificationOutput(t, keys)
		setQualificationHeaders(w, true)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "fixture-resolved",
			"choices": []any{map[string]any{
				"message": map[string]any{"content": content},
			}},
		})
	}))
	defer server.Close()

	report := runQualification(context.Background(), fixtureConfiguration(server.URL, true), server.Client())
	if report.Success || report.Status != "recall_mismatch" || report.ShareHits != 63 || report.LogicalKeyHits != 31 {
		t.Fatalf("report=%#v", report)
	}
	encoded, _ := json.Marshal(report)
	if strings.Contains(string(encoded), responseSecret) {
		t.Fatalf("report leaked model output: %s", encoded)
	}
}

func TestRunQualificationRequiresPythonEvidenceByDefault(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request chatCompletionRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		content := marshalQualificationOutput(t, keysFromPrompt(request.Messages[0].Content))
		setQualificationHeaders(w, false)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "fixture-resolved",
			"choices": []any{map[string]any{
				"message": map[string]any{"content": content},
			}},
		})
	}))
	defer server.Close()

	required := fixtureConfiguration(server.URL, true)
	report := runQualification(context.Background(), required, server.Client())
	if report.Success || report.Status != "evidence_unconfirmed" || report.FailureCode != "full_scan_tool_unconfirmed" {
		t.Fatalf("required report=%#v", report)
	}
	if report.ShareHits != report.ShareTotal || report.LogicalKeyHits != report.LogicalKeyTotal {
		t.Fatalf("recall should still be graded before evidence failure: %#v", report.recallMetrics)
	}

	optedOut := fixtureConfiguration(server.URL, false)
	report = runQualification(context.Background(), optedOut, server.Client())
	if !report.Success || report.Status != "passed" || report.PythonToolRequired {
		t.Fatalf("opt-out report=%#v", report)
	}
}

func TestCorpusIsSeededStratifiedAndPairsSpanHalf(t *testing.T) {
	const (
		estimatedTokens = 16_384
		keyCount        = 32
	)
	first, err := buildCorpus(estimatedTokens, keyCount, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildCorpus(estimatedTokens, keyCount, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	different, err := buildCorpus(estimatedTokens, keyCount, "fixture-seed-anti-rag-v2-other")
	if err != nil {
		t.Fatal(err)
	}
	if first.SHA256 != second.SHA256 || first.Text != second.Text {
		t.Fatal("same seed did not reproduce the corpus")
	}
	if first.SHA256 == different.SHA256 || first.Text == different.Text {
		t.Fatal("different seed reproduced the same corpus")
	}
	if len(first.Keys) != keyCount || len(first.Shares) != keyCount*2 {
		t.Fatalf("keys=%d shares=%d", len(first.Keys), len(first.Shares))
	}
	for stratum, reference := range first.Shares {
		if reference.Share.Stratum != stratum {
			t.Fatalf("share stratum=%d at sorted index=%d", reference.Share.Stratum, stratum)
		}
		assignment := shareAssignment(reference)
		if strings.Count(first.Text, assignment) != 1 {
			t.Fatalf("assignment %q does not occur exactly once", assignment)
		}
	}
	for _, key := range first.Keys {
		if key.A.Stratum >= keyCount || key.B.Stratum != key.A.Stratum+keyCount {
			t.Fatalf("key %q strata a=%d b=%d", key.ID, key.A.Stratum, key.B.Stratum)
		}
		separation := key.B.Position - key.A.Position
		if separation < estimatedTokens/2-1 || separation > estimatedTokens/2+1 {
			t.Fatalf("key %q separation=%d", key.ID, separation)
		}
	}
}

func TestGraderRejectsTopKRetrieval(t *testing.T) {
	fixture := mustCorpus(t, 65_536, 256, fixtureSeed)
	for _, topK := range []int{8, 32, 64} {
		t.Run(strconv.Itoa(topK), func(t *testing.T) {
			selected := topKSeedRankedStrata(fixture, topK)
			content := outputForSelectedStrata(t, fixture, selected)
			metrics, exact, err := gradeQualificationOutput(content, fixture)
			if err != nil {
				t.Fatal(err)
			}
			if exact || metrics.ShareHits != topK || metrics.ShareHits == metrics.ShareTotal {
				t.Fatalf("top-k=%d exact=%v metrics=%#v", topK, exact, metrics)
			}
		})
	}
}

func TestGraderRejectsHeadTailOnlyRetrieval(t *testing.T) {
	fixture := mustCorpus(t, 65_536, 256, fixtureSeed)
	selected := make(map[int]bool)
	for _, reference := range fixture.Shares {
		position := reference.Share.Position
		if position < fixture.EstimatedTokens/10 || position >= fixture.EstimatedTokens*9/10 {
			selected[reference.Share.Stratum] = true
		}
	}
	metrics, exact, err := gradeQualificationOutput(outputForSelectedStrata(t, fixture, selected), fixture)
	if err != nil {
		t.Fatal(err)
	}
	if exact || metrics.MiddleShareHits != 0 || metrics.HeadShareHits == 0 || metrics.TailShareHits == 0 || metrics.LongestMissingShareRun == 0 {
		t.Fatalf("head-tail exact=%v metrics=%#v", exact, metrics)
	}
}

func TestGraderRejectsOneSharePerKey(t *testing.T) {
	fixture := mustCorpus(t, 65_536, 256, fixtureSeed)
	selected := make(map[int]bool, len(fixture.Keys))
	for _, key := range fixture.Keys {
		selected[key.A.Stratum] = true
	}
	metrics, exact, err := gradeQualificationOutput(outputForSelectedStrata(t, fixture, selected), fixture)
	if err != nil {
		t.Fatal(err)
	}
	if exact || metrics.ShareHits != len(fixture.Keys) || metrics.ShareAHits != len(fixture.Keys) ||
		metrics.ShareBHits != 0 || metrics.LogicalKeyHits != 0 || metrics.LongestMissingShareRun != len(fixture.Keys) {
		t.Fatalf("half-share exact=%v metrics=%#v", exact, metrics)
	}
}

func TestGraderRejectsPreviousSeedOutput(t *testing.T) {
	previous := mustCorpus(t, 65_536, 256, "fixture-seed-previous-trial")
	current := mustCorpus(t, 65_536, 256, "fixture-seed-current-trial")
	_, exact, err := gradeQualificationOutput(exactQualificationOutput(t, previous), current)
	if err == nil || exact {
		t.Fatalf("previous-seed output accepted: exact=%v err=%v", exact, err)
	}
}

func TestGraderRejectsDuplicateKeysAndShares(t *testing.T) {
	fixture := mustCorpus(t, 4_096, 32, fixtureSeed)
	key := fixture.Keys[0]
	quotedID := strconv.Quote(key.ID)
	quotedA := strconv.Quote(key.A.Value)
	quotedB := strconv.Quote(key.B.Value)

	duplicateShare := `{"keys":{` + quotedID + `:{"a":` + quotedA + `,"a":` + quotedA + `,"b":` + quotedB + `}}}`
	if _, _, err := gradeQualificationOutput(duplicateShare, fixture); err == nil {
		t.Fatal("duplicate share field was accepted")
	}

	pair := `{"a":` + quotedA + `,"b":` + quotedB + `}`
	duplicateKey := `{"keys":{` + quotedID + `:` + pair + `,` + quotedID + `:` + pair + `}}`
	if _, _, err := gradeQualificationOutput(duplicateKey, fixture); err == nil {
		t.Fatal("duplicate logical key was accepted")
	}
}

func TestGraderRejectsExtraKeysAndFields(t *testing.T) {
	fixture := mustCorpus(t, 4_096, 32, fixtureSeed)
	returned := returnedPairsFromFixture(fixture)
	returned["k_unexpected"] = returnedShares{A: "s_extra_a", B: "s_extra_b", HasA: true, HasB: true}
	if _, _, err := gradeQualificationOutput(marshalQualificationOutput(t, returned), fixture); err == nil {
		t.Fatal("unexpected logical key was accepted")
	}

	key := fixture.Keys[0]
	extraField := `{"keys":{` + strconv.Quote(key.ID) + `:{"a":` + strconv.Quote(key.A.Value) +
		`,"b":` + strconv.Quote(key.B.Value) + `,"c":"extra"}}}`
	if _, _, err := gradeQualificationOutput(extraField, fixture); err == nil {
		t.Fatal("unexpected share field was accepted")
	}
}

func TestLoadConfigurationAllowsAutoAndDefinesMarkerSemantics(t *testing.T) {
	t.Setenv("GPTWEB_CONTEXT_SMOKE_MODEL", "auto")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_ESTIMATED_TOKENS", "1024")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_MARKERS", "32")
	t.Setenv("GPTWEB_CONTEXT_SMOKE_SEED", fixtureSeed)
	t.Setenv("GPTWEB_CONTEXT_SMOKE_REQUIRE_PYTHON_TOOL", "")
	cfg, err := loadConfiguration()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "auto" || cfg.MarkerCount != 32 || !cfg.RequirePython || cfg.SeedSource != "environment" {
		t.Fatalf("configuration=%#v", cfg)
	}
	report := baseReport(cfg)
	if report.LogicalKeyTotal != 32 || report.ShareTotal != 64 || report.StrataTotal != 64 {
		t.Fatalf("marker semantics=%#v", report.recallMetrics)
	}

	t.Setenv("GPTWEB_CONTEXT_SMOKE_REQUIRE_PYTHON_TOOL", "false")
	cfg, err = loadConfiguration()
	if err != nil || cfg.RequirePython {
		t.Fatalf("python opt-out cfg=%#v err=%v", cfg, err)
	}

	t.Setenv("GPTWEB_CONTEXT_SMOKE_MARKERS", "31")
	if _, err := loadConfiguration(); safeFailureCode(err, "") != "invalid_marker_count" {
		t.Fatalf("marker error=%v", err)
	}
}

func TestRandomSeedIsSafeAndFresh(t *testing.T) {
	first, err := randomSeed()
	if err != nil {
		t.Fatal(err)
	}
	second, err := randomSeed()
	if err != nil {
		t.Fatal(err)
	}
	if first == second || len(first) != 64 || len(second) != 64 || !safeSeed(first) || !safeSeed(second) {
		t.Fatalf("first=%q second=%q", first, second)
	}
}

func fixtureConfiguration(baseURL string, requirePython bool) configuration {
	return configuration{
		BaseURL:         baseURL,
		Model:           "fixture-model",
		Seed:            fixtureSeed,
		SeedSource:      "environment",
		EstimatedTokens: 4_096,
		MarkerCount:     32,
		RequirePython:   requirePython,
		Timeout:         5 * time.Second,
	}
}

func setQualificationHeaders(w http.ResponseWriter, includePython bool) {
	w.Header().Set("X-GPTWeb-Resolved-Model", "fixture-resolved")
	w.Header().Set("X-GPTWeb-Context-Mode", "file-input")
	w.Header().Set("X-GPTWeb-Context-Model", "fixture-context-model")
	w.Header().Set("X-GPTWeb-Context-Input-Bytes", "100000")
	w.Header().Set("X-GPTWeb-Context-Document-Bytes", "101000")
	w.Header().Set("X-GPTWeb-Context-Parts", "1")
	if includePython {
		w.Header().Set("X-GPTWeb-Tools-Used", "python")
	}
}

func mustCorpus(t *testing.T, estimatedTokens, markerCount int, seed string) corpusFixture {
	t.Helper()
	fixture, err := buildCorpus(estimatedTokens, markerCount, seed)
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func keysFromPrompt(prompt string) map[string]returnedShares {
	keys := make(map[string]returnedShares)
	for _, field := range strings.Fields(prompt) {
		kind := ""
		rest := ""
		switch {
		case strings.HasPrefix(field, shareAPrefix):
			kind = "a"
			rest = strings.TrimPrefix(field, shareAPrefix)
		case strings.HasPrefix(field, shareBPrefix):
			kind = "b"
			rest = strings.TrimPrefix(field, shareBPrefix)
		default:
			continue
		}
		parts := strings.SplitN(rest, "=", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			continue
		}
		pair := keys[parts[0]]
		if kind == "a" {
			pair.A = parts[1]
			pair.HasA = true
		} else {
			pair.B = parts[1]
			pair.HasB = true
		}
		keys[parts[0]] = pair
	}
	return keys
}

func allPairsComplete(keys map[string]returnedShares) bool {
	for _, pair := range keys {
		if !pair.HasA || !pair.HasB {
			return false
		}
	}
	return true
}

func returnedPairsFromFixture(fixture corpusFixture) map[string]returnedShares {
	keys := make(map[string]returnedShares, len(fixture.Keys))
	for _, key := range fixture.Keys {
		keys[key.ID] = returnedShares{A: key.A.Value, B: key.B.Value, HasA: true, HasB: true}
	}
	return keys
}

func exactQualificationOutput(t *testing.T, fixture corpusFixture) string {
	t.Helper()
	return marshalQualificationOutput(t, returnedPairsFromFixture(fixture))
}

func marshalQualificationOutput(t *testing.T, returned map[string]returnedShares) string {
	t.Helper()
	keys := make(map[string]map[string]string, len(returned))
	for keyID, pair := range returned {
		shares := make(map[string]string, 2)
		if pair.HasA {
			shares["a"] = pair.A
		}
		if pair.HasB {
			shares["b"] = pair.B
		}
		keys[keyID] = shares
	}
	content, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func outputForSelectedStrata(t *testing.T, fixture corpusFixture, selected map[int]bool) string {
	t.Helper()
	returned := make(map[string]returnedShares)
	for _, key := range fixture.Keys {
		var pair returnedShares
		if selected[key.A.Stratum] {
			pair.A = key.A.Value
			pair.HasA = true
		}
		if selected[key.B.Stratum] {
			pair.B = key.B.Value
			pair.HasB = true
		}
		if pair.HasA || pair.HasB {
			returned[key.ID] = pair
		}
	}
	return marshalQualificationOutput(t, returned)
}

func topKSeedRankedStrata(fixture corpusFixture, topK int) map[int]bool {
	strata := make([]int, len(fixture.Shares))
	for stratum := range strata {
		strata[stratum] = stratum
	}
	sort.Slice(strata, func(left, right int) bool {
		leftDigest := derivedDigest(fixture.SHA256, "top-k-calibration", strata[left])
		rightDigest := derivedDigest(fixture.SHA256, "top-k-calibration", strata[right])
		comparison := strings.Compare(string(leftDigest[:]), string(rightDigest[:]))
		if comparison == 0 {
			return strata[left] < strata[right]
		}
		return comparison < 0
	})
	selected := make(map[int]bool, topK)
	for _, stratum := range strata[:topK] {
		selected[stratum] = true
	}
	return selected
}
