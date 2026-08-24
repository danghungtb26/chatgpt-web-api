package openai

import "github.com/5yu4n/gptweb2api/internal/chatgpt"

type GPTWebMetadata struct {
	Limits    []GPTWebFeatureLimit     `json:"limits,omitempty"`
	ToolsUsed []string                 `json:"tools_used,omitempty"`
	Progress  *GPTWebReasoningProgress `json:"progress,omitempty"`
}

type GPTWebFeatureLimit struct {
	FeatureName string  `json:"feature_name"`
	Remaining   float64 `json:"remaining"`
	ResetAfter  string  `json:"reset_after,omitempty"`
}

type GPTWebReasoningProgress struct {
	Percent             *float64 `json:"percent,omitempty"`
	InitialText         string   `json:"initial_text,omitempty"`
	FinishedText        string   `json:"finished_text,omitempty"`
	FinishedDurationSec *float64 `json:"finished_duration_sec,omitempty"`
	ThinkingEffort      string   `json:"thinking_effort,omitempty"`
}

type gptwebMetadataState struct {
	value GPTWebMetadata
	dirty bool
}

func (s *gptwebMetadataState) Update(ev chatgpt.Event) {
	if ev.ToolUsed != "" {
		found := false
		for _, tool := range s.value.ToolsUsed {
			if tool == ev.ToolUsed {
				found = true
				break
			}
		}
		if !found {
			s.value.ToolsUsed = append(s.value.ToolsUsed, ev.ToolUsed)
			s.dirty = true
		}
	}
	if len(ev.Limits) != 0 {
		limits := make([]GPTWebFeatureLimit, 0, len(ev.Limits))
		for _, limit := range ev.Limits {
			limits = append(limits, GPTWebFeatureLimit{
				FeatureName: limit.FeatureName,
				Remaining:   limit.Remaining,
				ResetAfter:  limit.ResetAfter,
			})
		}
		s.value.Limits = limits
		s.dirty = true
	}
	if ev.Progress != nil {
		progress := &GPTWebReasoningProgress{
			InitialText:    ev.Progress.InitialText,
			FinishedText:   ev.Progress.FinishedText,
			ThinkingEffort: ev.Progress.ThinkingEffort,
		}
		if ev.Progress.Percent != nil {
			value := *ev.Progress.Percent
			progress.Percent = &value
		}
		if ev.Progress.FinishedDurationSec != nil {
			value := *ev.Progress.FinishedDurationSec
			progress.FinishedDurationSec = &value
		}
		s.value.Progress = progress
		s.dirty = true
	}
}

func (s *gptwebMetadataState) Snapshot() *GPTWebMetadata {
	if len(s.value.Limits) == 0 && len(s.value.ToolsUsed) == 0 && s.value.Progress == nil {
		return nil
	}
	out := &GPTWebMetadata{}
	if len(s.value.Limits) != 0 {
		out.Limits = append([]GPTWebFeatureLimit(nil), s.value.Limits...)
	}
	if len(s.value.ToolsUsed) != 0 {
		out.ToolsUsed = append([]string(nil), s.value.ToolsUsed...)
	}
	if s.value.Progress != nil {
		progress := *s.value.Progress
		if s.value.Progress.Percent != nil {
			value := *s.value.Progress.Percent
			progress.Percent = &value
		}
		if s.value.Progress.FinishedDurationSec != nil {
			value := *s.value.Progress.FinishedDurationSec
			progress.FinishedDurationSec = &value
		}
		out.Progress = &progress
	}
	return out
}

func (s *gptwebMetadataState) Consume() *GPTWebMetadata {
	if !s.dirty {
		return nil
	}
	s.dirty = false
	return s.Snapshot()
}
