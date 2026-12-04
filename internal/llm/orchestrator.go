package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"project-yume/internal/config"
	"project-yume/internal/modeladapter"
	"project-yume/internal/modelqueue"
	"project-yume/internal/utils"

	openai "github.com/sashabaranov/go-openai"
)

type Result struct {
	Response  openai.ChatCompletionResponse
	Task      Task
	Provider  string
	Model     string
	RequestID string
	Failure   *FailureSnapshot
}

type Orchestrator struct {
	providers []Provider
	models    map[Task]string
}

func NewOrchestrator(providers []Provider, models map[Task]string) (*Orchestrator, error) {
	validProviders := make([]Provider, 0, len(providers))
	for _, provider := range providers {
		if provider == nil || strings.TrimSpace(provider.Name()) == "" {
			continue
		}
		validProviders = append(validProviders, provider)
	}
	if len(validProviders) == 0 {
		return nil, fmt.Errorf("at least one LLM provider is required")
	}
	copyModels := make(map[Task]string, len(models))
	for task, model := range models {
		copyModels[normalizeTask(task)] = strings.TrimSpace(model)
	}
	return &Orchestrator{providers: validProviders, models: copyModels}, nil
}

func NewDefaultOrchestrator() *Orchestrator {
	cfg := config.GetConfig()
	models := map[Task]string{
		TaskReply:   cfg.AiReplyModel,
		TaskMemory:  cfg.AiMemoryModel,
		TaskPlanner: cfg.AiPlannerModel,
	}
	orchestrator, err := NewOrchestrator([]Provider{NewAIFunctionProvider()}, models)
	if err != nil {
		panic(err)
	}
	return orchestrator
}

func (o *Orchestrator) Model(task Task) string {
	if o == nil {
		return ""
	}
	task = normalizeTask(task)
	if model := strings.TrimSpace(o.models[task]); model != "" {
		return model
	}
	return strings.TrimSpace(config.GetConfig().AiModel)
}

func (o *Orchestrator) Complete(ctx context.Context, task Task, request openai.ChatCompletionRequest) (Result, error) {
	if o == nil || len(o.providers) == 0 {
		return Result{}, fmt.Errorf("LLM orchestrator is not configured")
	}
	task = normalizeTask(task)
	if !modelqueue.HasPriority(ctx) && task != TaskReply {
		ctx = modelqueue.Background(ctx)
	}
	if strings.TrimSpace(request.Model) == "" {
		request.Model = o.Model(task)
	}
	requestID := utils.NewRequestID("model")
	// Match provider defaults before recording the actual request body.
	if request.MaxTokens == 0 {
		request.MaxTokens = config.GetConfig().AiMaxTokens
	}
	if request.Temperature == 0 {
		request.Temperature = config.GetConfig().AiTemperature
	}
	if request.TopP == 0 {
		request.TopP = config.GetConfig().AiTopP
	}
	request.Stream = false
	prepared, err := modeladapter.PrepareContext(ctx, request, modelInputOptions())
	if err != nil {
		return Result{Task: task, Model: request.Model, RequestID: requestID}, fmt.Errorf("prepare model request: %w", err)
	}
	request = prepared
	for _, provider := range o.providers {
		finish, auditErr := beginAudit(ctx, requestID, task, provider.Name(), request)
		if auditErr != nil {
			return Result{}, fmt.Errorf("persist LLM request: %w", auditErr)
		}
		response, err := completeWithCancellation(ctx, provider, request)
		if saveErr := finish(response, err); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("persist LLM response: %w", saveErr))
		}
		if err != nil {
			snapshot := NewFailureSnapshot(task, provider.Name(), request.Model, requestID, request, err)
			return Result{Task: task, Provider: provider.Name(), Model: request.Model, RequestID: requestID, Failure: &snapshot}, err
		}
		model := strings.TrimSpace(response.Model)
		if model == "" {
			model = request.Model
		}
		return Result{Response: response, Task: task, Provider: provider.Name(), Model: model, RequestID: requestID}, nil
	}
	err = fmt.Errorf("no LLM provider available for task %s", task)
	snapshot := NewFailureSnapshot(task, "", request.Model, requestID, request, err)
	return Result{Task: task, Model: request.Model, RequestID: requestID, Failure: &snapshot}, err
}

// A cancelled turn releases the processor even if a provider returns late.
// Its buffered result is discarded and never reaches tools or delivery.
func completeWithCancellation(ctx context.Context, provider Provider, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	if err := ctx.Err(); err != nil {
		return openai.ChatCompletionResponse{}, err
	}
	type completion struct {
		response openai.ChatCompletionResponse
		err      error
	}
	done := make(chan completion, 1)
	go func() {
		response, err := provider.Complete(ctx, request)
		done <- completion{response: response, err: err}
	}()
	select {
	case <-ctx.Done():
		return openai.ChatCompletionResponse{}, ctx.Err()
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return openai.ChatCompletionResponse{}, err
		}
		return result.response, result.err
	}
}
