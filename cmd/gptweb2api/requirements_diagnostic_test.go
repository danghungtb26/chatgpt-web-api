package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type requirementsDiagnosticFakeBackend struct {
	streamErr error
	models    []chatgpt.Model
}

func (f requirementsDiagnosticFakeBackend) Stream(context.Context, chatgpt.Request, func(chatgpt.Event) error) error {
	return f.streamErr
}

func (f requirementsDiagnosticFakeBackend) Models(context.Context) ([]chatgpt.Model, error) {
	return f.models, nil
}

func TestRequirementsDiagnosticBackendAnnotatesForbiddenWithoutProvider(t *testing.T) {
	upstream := &chatgpt.UpstreamError{
		Cause:      chatgpt.ErrUpstreamForbidden,
		StatusCode: 403,
		Message:    "request was forbidden by the upstream service",
	}
	backend := requirementsDiagnosticBackend{
		Backend:    requirementsDiagnosticFakeBackend{streamErr: upstream},
		Configured: false,
	}

	err := backend.Stream(context.Background(), chatgpt.Request{}, func(chatgpt.Event) error { return nil })
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, chatgpt.ErrUpstreamForbidden) {
		t.Fatalf("expected ErrUpstreamForbidden, got %v", err)
	}
	if !strings.Contains(err.Error(), "no requirements provider is configured") {
		t.Fatalf("missing actionable requirements diagnostic: %v", err)
	}
}

func TestRequirementsDiagnosticBackendPreservesConfiguredProviderError(t *testing.T) {
	upstream := &chatgpt.UpstreamError{
		Cause:      chatgpt.ErrUpstreamForbidden,
		StatusCode: 403,
		Message:    "request was forbidden by the upstream service",
	}
	backend := requirementsDiagnosticBackend{
		Backend:    requirementsDiagnosticFakeBackend{streamErr: upstream},
		Configured: true,
	}

	err := backend.Stream(context.Background(), chatgpt.Request{}, func(chatgpt.Event) error { return nil })
	if err != upstream {
		t.Fatalf("expected original error, got %v", err)
	}
}

func TestRequirementsDiagnosticBackendForwardsModels(t *testing.T) {
	backend := requirementsDiagnosticBackend{
		Backend: requirementsDiagnosticFakeBackend{
			models: []chatgpt.Model{{ID: "fixture-model", Name: "Fixture Model"}},
		},
	}

	models, err := backend.Models(context.Background())
	if err != nil {
		t.Fatalf("Models returned error: %v", err)
	}
	if len(models) != 1 || models[0].ID != "fixture-model" {
		t.Fatalf("unexpected models: %#v", models)
	}
}
