package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type requirementsBackend interface {
	Stream(context.Context, chatgpt.Request, func(chatgpt.Event) error) error
	Models(context.Context) ([]chatgpt.Model, error)
}

type requirementsDiagnosticBackend struct {
	Backend    requirementsBackend
	Configured bool
}

func (b requirementsDiagnosticBackend) Stream(ctx context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	err := b.Backend.Stream(ctx, in, emit)
	if err == nil || b.Configured || !errors.Is(err, chatgpt.ErrUpstreamForbidden) {
		return err
	}
	return fmt.Errorf(
		"conversation request was forbidden while no requirements provider is configured; successful ChatGPT Web flows may require a prepare stage and operator-supplied short-lived requirements headers: %w",
		err,
	)
}

func (b requirementsDiagnosticBackend) Models(ctx context.Context) ([]chatgpt.Model, error) {
	return b.Backend.Models(ctx)
}

// GenerateImage forwards image generation to the wrapped transport when it
// supports one, so wrappers stacked outside this diagnostic layer keep a
// working generation path in direct-only deployments.
func (b requirementsDiagnosticBackend) GenerateImage(ctx context.Context, in chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	type imageBackend interface {
		GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
	}
	if generator, ok := any(b.Backend).(imageBackend); ok {
		return generator.GenerateImage(ctx, in)
	}
	return chatgpt.ImageGenerationResult{}, errors.New("no configured transport supports image generation")
}
