package chatgpt

import (
	"strings"
	"testing"
)

func TestParseWebSSEExtractsFeatureLimits(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"type":"conversation_detail_metadata","limits_progress":[{"feature_name":"deep_research","remaining":250,"reset_after":"2026-06-07T18:34:14Z"},{"feature_name":"image_gen","remaining":935,"reset_after":"2026-08-02T00:00:00Z"}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var limits []FeatureLimit
	if err := parseWebSSE(strings.NewReader(stream), func(ev Event) error {
		if len(ev.Limits) != 0 {
			limits = ev.Limits
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(limits) != 2 {
		t.Fatalf("limits=%#v", limits)
	}
	if limits[0].FeatureName != "deep_research" || limits[0].Remaining != 250 {
		t.Fatalf("first limit=%#v", limits[0])
	}
	if limits[1].FeatureName != "image_gen" || limits[1].ResetAfter != "2026-08-02T00:00:00Z" {
		t.Fatalf("second limit=%#v", limits[1])
	}
}

func TestParseWebSSEExtractsNestedFeatureLimits(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"v":{"type":"conversation_detail_metadata","limits_progress":[{"feature_name":"odyssey","remaining":398}]}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var limits []FeatureLimit
	if err := parseWebSSE(strings.NewReader(stream), func(ev Event) error {
		if len(ev.Limits) != 0 {
			limits = ev.Limits
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(limits) != 1 || limits[0].FeatureName != "odyssey" || limits[0].Remaining != 398 {
		t.Fatalf("limits=%#v", limits)
	}
}

func TestSegmentParserDoesNotTreatNestedMetadataAsBarePatch(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"v":{"type":"conversation_detail_metadata","limits_progress":[{"feature_name":"image_gen","remaining":12}]}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var limits []FeatureLimit
	decoder := &webSSEDecoder{emit: func(ev Event) error {
		if len(ev.Limits) != 0 {
			limits = ev.Limits
		}
		return nil
	}}
	result, err := parseWebSSESegment(strings.NewReader(stream), decoder)
	if err != nil {
		t.Fatal(err)
	}
	if !result.SawDone {
		t.Fatal("segment did not observe terminal marker")
	}
	if len(limits) != 1 || limits[0].FeatureName != "image_gen" || limits[0].Remaining != 12 {
		t.Fatalf("limits=%#v", limits)
	}
	if decoder.state != nil {
		t.Fatalf("metadata mutated patch state: %#v", decoder.state)
	}
}

func TestParseWebSSEExtractsProgressWithoutLeakingHiddenText(t *testing.T) {
	stream := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"reasoning-1","author":{"role":"assistant"},"recipient":"tool","content":{"content_type":"text","parts":["private reasoning text"]},"metadata":{"is_visually_hidden_from_conversation":true,"initial_text":"Reasoning","finished_text":"Thought for 7s","finished_duration_sec":7,"pro_progress":71.42857142857143,"thinking_effort":"standard"}},"conversation_id":"conv-1"}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var progress *ReasoningProgress
	var text strings.Builder
	if err := parseWebSSE(strings.NewReader(stream), func(ev Event) error {
		if ev.Progress != nil {
			progress = ev.Progress
		}
		text.WriteString(ev.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if progress == nil {
		t.Fatal("missing progress")
	}
	if progress.Percent == nil || *progress.Percent != 71.42857142857143 {
		t.Fatalf("percent=%v", progress.Percent)
	}
	if progress.InitialText != "Reasoning" || progress.FinishedText != "Thought for 7s" {
		t.Fatalf("progress=%#v", progress)
	}
	if progress.FinishedDurationSec == nil || *progress.FinishedDurationSec != 7 || progress.ThinkingEffort != "standard" {
		t.Fatalf("progress=%#v", progress)
	}
	if text.Len() != 0 {
		t.Fatalf("hidden text leaked: %q", text.String())
	}
}

func TestFeatureLimitsRejectsInvalidEntriesAndDeduplicates(t *testing.T) {
	event := map[string]any{
		"type": "conversation_detail_metadata",
		"limits_progress": []any{
			map[string]any{"feature_name": "image_gen", "remaining": float64(10)},
			map[string]any{"feature_name": "image_gen", "remaining": float64(9)},
			map[string]any{"feature_name": "", "remaining": float64(1)},
			map[string]any{"feature_name": "bad", "remaining": "many"},
		},
	}
	limits := featureLimitsFromEvent(event)
	if len(limits) != 1 || limits[0].FeatureName != "image_gen" || limits[0].Remaining != 10 {
		t.Fatalf("limits=%#v", limits)
	}
}
