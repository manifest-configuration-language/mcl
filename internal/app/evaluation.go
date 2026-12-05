package app

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"time"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

// EvaluationOperation selects the output needed by an application request.
type EvaluationOperation uint8

const (
	EvaluationOperationCheck EvaluationOperation = iota + 1
	EvaluationOperationEvaluate
	EvaluationOperationRender
	EvaluationOperationBundle
)

// EvaluationRequest supplies the input and output requirements for one application operation.
type EvaluationRequest struct {
	Input              mcl.EvaluationInput
	Operation          EvaluationOperation
	Phase              string
	LifecycleOperation mcl.Operation
	Parameters         map[string]jsontext.Value
	Options            mcl.EvaluationOptions
	DependencyMode     mcl.DependencyMode
}

// EvaluationResult contains the evaluated bundle and the requested rendering.
type EvaluationResult struct {
	Bundle    mcl.Bundle
	ReadFiles []string
	Output    []byte
	Files     []mcl.RenderedFile
	SourceMap mcl.ManifestSourceMap
}

// EvaluationService evaluates project source and produces operation-specific output.
type EvaluationService struct {
	Timeout time.Duration
}

func (service EvaluationService) Run(ctx context.Context, request EvaluationRequest) (EvaluationResult, error) {
	if ctx == nil {
		return EvaluationResult{}, errors.New("evaluation context is required")
	}
	if request.Operation < EvaluationOperationCheck || request.Operation > EvaluationOperationBundle {
		return EvaluationResult{}, errors.New("unsupported evaluation operation")
	}
	if request.Phase != "" && request.Operation != EvaluationOperationRender {
		return EvaluationResult{}, errors.New("phase requires render operation")
	}
	if request.Phase != "" && request.LifecycleOperation != "" {
		return EvaluationResult{}, errors.New("phase and lifecycle operation cannot be combined")
	}
	if service.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, service.Timeout)
		defer cancel()
	}

	evaluation, err := mcl.Evaluate(ctx, mcl.EvaluationRequest{
		Input:          request.Input,
		Operation:      request.LifecycleOperation,
		Parameters:     request.Parameters,
		Options:        request.Options,
		DependencyMode: request.DependencyMode,
	})
	if err != nil {
		return EvaluationResult{ReadFiles: evaluation.ReadFiles}, err
	}
	result := EvaluationResult{
		Bundle:    evaluation.Bundle,
		ReadFiles: evaluation.ReadFiles,
	}
	if request.Operation == EvaluationOperationCheck || request.Operation == EvaluationOperationRender {
		if err := mcl.ValidateBundleOutput(evaluation.Bundle); err != nil {
			return EvaluationResult{}, err
		}
	}
	if request.Operation == EvaluationOperationCheck || request.Operation == EvaluationOperationBundle {
		return result, nil
	}

	if request.LifecycleOperation != "" {
		result.Files, err = mcl.RenderOperation(evaluation.Bundle, string(request.LifecycleOperation))
	} else if request.Operation == EvaluationOperationRender && request.Phase != "" {
		result.Output, result.SourceMap, err = mcl.RenderPhaseWithSourceMap(evaluation.Bundle, request.Phase)
	} else if request.Operation == EvaluationOperationRender {
		result.Output, result.SourceMap, err = mcl.RenderWithSourceMap(evaluation.Bundle)
	} else if request.Operation == EvaluationOperationEvaluate {
		result.Output, err = mcl.Render(evaluation.Bundle)
	} else {
		return EvaluationResult{}, errors.New("unsupported evaluation operation")
	}
	if err != nil {
		return EvaluationResult{}, err
	}

	return result, nil
}
