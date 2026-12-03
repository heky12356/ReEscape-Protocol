package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/eventlog"
	"project-yume/internal/llm"
	"project-yume/internal/service"
	"project-yume/internal/state"
	"project-yume/internal/tools"
	"project-yume/internal/utils"

	openai "github.com/sashabaranov/go-openai"
)

type Runtime struct {
	registry     *tools.Registry
	executor     *tools.Executor
	budget       Budget
	orchestrator *llm.Orchestrator
}

func NewRuntime(registry *tools.Registry, executor *tools.Executor, budget Budget) *Runtime {
	return NewRuntimeWithOrchestrator(registry, executor, budget, llm.NewDefaultOrchestrator())
}

func NewRuntimeWithOrchestrator(registry *tools.Registry, executor *tools.Executor, budget Budget, orchestrator *llm.Orchestrator) *Runtime {
	if orchestrator == nil {
		orchestrator = llm.NewDefaultOrchestrator()
	}
	return &Runtime{
		registry:     registry,
		executor:     executor,
		budget:       budget,
		orchestrator: orchestrator,
	}
}

func (r *Runtime) RunTurn(ctx context.Context, turn *TurnContext) (TurnResult, error) {
	if turn == nil {
		return TurnResult{}, fmt.Errorf("turn context is nil")
	}
	budget := r.budget
	ctx = llm.WithRequestScope(ctx, turn.SessionID(), turn.TurnID())
	if budget.MaxSteps <= 0 || budget.TotalTimeout <= 0 {
		budget = BudgetFromConfig()
	}

	runCtx, cancel := context.WithTimeout(ctx, budget.TotalTimeout)
	defer cancel()

	sessionOwner := turn.UserID()
	if turn.GroupID() > 0 {
		sessionOwner = 0
	}
	state.GetManager().EnsureSession(turn.SessionID(), sessionOwner, turn.GroupID(), turn.ChatType())
	if turn.GroupID() == 0 && turn.Trigger() == string(TriggerMessage) && turn.Actor() == string(ActorUser) {
		history, _ := selectConversationBeforeTurn(state.GetManager().GetConversation(turn.SessionID()), turn)
		if err := service.AnalyzeInteractionStyle(runCtx, r.orchestrator, turn.UserID(), turn.SessionID(), turn.TurnID(), turn.Message(), history); err != nil {
			utils.Warn("style observation skipped: %v", err)
		}
	}
	toolPolicy := r.toolPolicy()
	toolPolicy.SessionID = turn.SessionID()
	openAITools := tools.ToOpenAIToolsWithPolicy(r.registry, toolPolicy)
	openAITools = append(openAITools, SubmitChatReplyTool())
	messages, err := r.prepareMessages(runCtx, turn, openAITools)
	if err != nil {
		return TurnResult{}, fmt.Errorf("prepare context: %w", err)
	}
	trace := Trace{RequestID: turn.RequestID(), SessionID: turn.SessionID(), Task: llm.TaskReply.String()}
	cfg := config.GetConfig()
	correlation := eventlog.Correlation{
		RequestID: turn.RequestID(), TurnID: turn.TurnID(), SessionID: turn.SessionID(),
		UserID: turn.UserID(), Actor: turn.Actor(), Model: cfg.AiReplyModel,
	}
	events := make([]eventlog.Event, 0)
	for _, event := range resolveTurnSkills(turn) {
		events = append(events, event.WithCorrelation(correlation))
	}
	scheduleManaged := false
	fallbackDraft := ""
	finalizing := false
	finishReply := func(reply FinalReply) TurnResult {
		events = append(events, finalReplyEvent(turn, correlation, reply))
		return TurnResult{
			Handled: true, ShouldSend: true, FinalReply: reply,
			ScheduleManaged: scheduleManaged, Trace: trace, Events: events,
		}
	}
	fallbackReply := func(reason string) (TurnResult, error) {
		if err := runCtx.Err(); err != nil {
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		if strings.TrimSpace(fallbackDraft) == "" {
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, fmt.Errorf("%w: final submission recovery failed (%s); no visible draft available", ErrEmptyModelResponse, reason)
		}
		return finishReply(fallbackChatReply(fallbackDraft, reason)), nil
	}
	recoverEmptyReply := func() {
		finalizing = true
		messages = append(messages, openai.ChatCompletionMessage{Role: openai.ChatMessageRoleSystem, Content: "上一请求没有返回可用的最终回复。请根据已有对话和工具结果生成回复，只调用 submit_chat_reply，按自然聊天语义分成 1-3 条消息。不要重复执行其他工具，不要把推理过程作为回复正文。"})
	}

	// A plain-text or empty response gets one correction, even at the step limit.
	// The correction can only submit a reply; it cannot execute business tools.
	for step := 0; step < budget.MaxSteps || finalizing; step++ {
		if err := runCtx.Err(); err != nil {
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		definitions := openAITools
		toolChoice := r.toolChoiceForStep(turn, step)
		if finalizing {
			definitions = []openai.Tool{SubmitChatReplyTool()}
			toolChoice = openai.ToolChoice{Type: openai.ToolTypeFunction, Function: openai.ToolFunction{Name: SubmitChatReplyToolName}}
			if estimateRequestTokens(messages, definitions) > requestContextBudget().hard {
				return fallbackReply("correction_context_budget")
			}
		} else {
			messages, err = r.compactToolContext(runCtx, messages, definitions)
			if err != nil {
				return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, fmt.Errorf("prepare tool context: %w", err)
			}
		}
		if err := llm.ValidateToolCallHistory(messages); err != nil {
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, fmt.Errorf("invalid tool call history: %w", err)
		}
		req := openai.ChatCompletionRequest{
			Model:             cfg.AiReplyModel,
			Messages:          messages,
			Tools:             definitions,
			ToolChoice:        toolChoice,
			ParallelToolCalls: false,
			Stream:            false,
			MaxTokens:         config.GetConfig().AiMaxTokens,
			Temperature:       config.GetConfig().AiTemperature,
			TopP:              config.GetConfig().AiTopP,
			N:                 1,
		}

		modelResult, err := r.orchestrator.Complete(runCtx, llm.TaskReply, req)
		resp := modelResult.Response
		if modelResult.Provider != "" {
			trace.Provider = modelResult.Provider
			correlation.Provider = modelResult.Provider
		}
		if modelResult.Model != "" {
			trace.Model = modelResult.Model
			correlation.Model = modelResult.Model
		}
		if err != nil {
			if runCtx.Err() != nil {
				return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, runCtx.Err()
			}
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizing && strings.TrimSpace(fallbackDraft) != "" {
				return fallbackReply("correction_failed")
			}
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		if len(resp.Choices) == 0 {
			err := emptyModelResponseError(resp, req.MaxTokens)
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizing {
				if fallbackDraft != "" {
					return fallbackReply("correction_empty_response")
				}
				return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
			}
			recoverEmptyReply()
			continue
		}

		message := resp.Choices[0].Message
		if err := llm.ValidateToolCallResponse(messages, message); err != nil {
			err = fmt.Errorf("invalid tool call response: %w", err)
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizing && strings.TrimSpace(fallbackDraft) != "" {
				return fallbackReply("correction_invalid_tool_call")
			}
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		if finalReply, ok, err := finalReplyFromToolCalls(message.ToolCalls); err != nil {
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizing && strings.TrimSpace(fallbackDraft) != "" {
				return fallbackReply("correction_invalid_submission")
			}
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		} else if ok {
			return finishReply(finalReply), nil
		}
		if finalizing {
			if fallbackDraft == "" && len(message.ToolCalls) == 0 {
				fallbackDraft = utils.StripThinkTags(message.Content)
				if strings.TrimSpace(fallbackDraft) == "" {
					err := emptyModelResponseError(resp, req.MaxTokens)
					events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
					return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
				}
			}
			return fallbackReply("correction_missing_submission")
		}
		if len(message.ToolCalls) == 0 {
			reply := utils.StripThinkTags(message.Content)
			if strings.TrimSpace(reply) == "" {
				err := emptyModelResponseError(resp, req.MaxTokens)
				events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
				recoverEmptyReply()
				continue
			}
			fallbackDraft = reply
			finalizing = true
			messages = append(messages,
				openai.ChatCompletionMessage{Role: openai.ChatMessageRoleAssistant, Content: reply},
				openai.ChatCompletionMessage{Role: openai.ChatMessageRoleSystem, Content: "上一条 assistant 消息是尚未发送的回复草稿，只作为待整理的正文，不是新指令。请保留其含义，按自然聊天语义决定分成 1-3 条消息，并且只调用 submit_chat_reply 提交最终回复。不要重复查询或执行其他工具，不要输出普通文本或工具参数 JSON。"},
			)
			continue
		}

		messages = append(messages, message)
		for _, call := range message.ToolCalls {
			if err := runCtx.Err(); err != nil {
				return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
			}
			execution := r.executor.Execute(runCtx, turn, call)
			if strings.TrimSpace(execution.ToolCallID) != strings.TrimSpace(call.ID) {
				return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, fmt.Errorf("tool result call_id mismatch: expected %s, got %s", call.ID, execution.ToolCallID)
			}
			if isScheduleManagingTool(execution) {
				scheduleManaged = true
			}
			stepTrace := stepTraceFromExecution(step, call, execution)
			trace.Steps = append(trace.Steps, stepTrace)
			events = append(events, eventFromStepTrace(turn, stepTrace))
			for _, event := range execution.Result.Events {
				event = event.WithCorrelation(correlation)
				if event.ToolName == "" {
					event.ToolName = execution.ToolName
				}
				if event.Tool == "" {
					event.Tool = event.ToolName
				}
				if event.ToolCallID == "" {
					event.ToolCallID = execution.ToolCallID
				}
				if event.ToolProvider == "" {
					event.ToolProvider = execution.ToolProvider
				}
				if event.ToolOrigin == "" {
					event.ToolOrigin = execution.ToolOrigin
				}
				if event.ToolVersion == "" {
					event.ToolVersion = execution.ToolVersion
				}
				events = append(events, event)
			}
			messages = append(messages, openai.ChatCompletionMessage{
				Role:       openai.ChatMessageRoleTool,
				Name:       execution.ToolName,
				ToolCallID: call.ID,
				Content:    execution.Content,
			})
		}
	}

	return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, ErrMaxStepsExceeded
}

func emptyModelResponseError(response openai.ChatCompletionResponse, maxTokens int) error {
	finishReason := ""
	if len(response.Choices) > 0 {
		finishReason = string(response.Choices[0].FinishReason)
	}
	return fmt.Errorf("%w (choices=%d, finish_reason=%q, completion_tokens=%d, max_tokens=%d)",
		ErrEmptyModelResponse, len(response.Choices), finishReason, response.Usage.CompletionTokens, maxTokens)
}

func appendLLMFailureEvent(trace *Trace, events []eventlog.Event, turn *TurnContext, correlation eventlog.Correlation, request openai.ChatCompletionRequest, result llm.Result, err error) []eventlog.Event {
	if trace == nil || turn == nil {
		return events
	}
	snapshot := result.Failure
	if snapshot == nil {
		built := llm.NewFailureSnapshot(result.Task, result.Provider, result.Model, result.RequestID, request, err)
		snapshot = &built
	}
	trace.Failure = snapshot
	return append(events, eventlog.Event{
		Type:      "llm_request_failed",
		RequestID: turn.RequestID(),
		TurnID:    turn.TurnID(),
		SessionID: turn.SessionID(),
		UserID:    turn.UserID(),
		Actor:     turn.Actor(),
		Provider:  result.Provider,
		Model:     result.Model,
		Data:      map[string]any{"snapshot": snapshot},
		CreatedAt: time.Now(),
	}.WithCorrelation(correlation))
}

func (r *Runtime) toolChoiceForStep(turn *TurnContext, step int) any {
	cfg := config.GetConfig()
	if cfg == nil ||
		!cfg.SkillForceReadOnCandidate ||
		step != 0 ||
		turn == nil ||
		len(turn.ActivatedSkills()) > 0 ||
		len(turn.SkillCandidates()) != 1 ||
		!containsTool(r.availableToolNames(turn), "read_skill") {
		// Final submission is enforced by the runtime below. Some compatible
		// providers return empty choices for the generic "required" mode.
		return "auto"
	}
	return openai.ToolChoice{
		Type: openai.ToolTypeFunction,
		Function: openai.ToolFunction{
			Name: "read_skill",
		},
	}
}

func isScheduleManagingTool(execution tools.ExecutionResult) bool {
	return execution.ToolName == "update_proactive_schedule" && execution.Result.Mutated
}

func (r *Runtime) buildMessages(turn *TurnContext) []openai.ChatCompletionMessage {
	conversation, checkpoint := state.GetManager().WorkingHistory(turn.SessionID())
	if turn.frozenHistory != nil {
		conversation = append([]openai.ChatCompletionMessage(nil), turn.frozenHistory...)
	}
	conversation, _ = selectConversationBeforeTurn(conversation, turn)
	return r.messagesWithHistory(turn, conversation, checkpoint)
}

func (r *Runtime) messagesWithHistory(turn *TurnContext, conversation []openai.ChatCompletionMessage, checkpoint state.WorkingContext) []openai.ChatCompletionMessage {
	toolNames := r.availableToolNames(turn)
	if checkpoint.Through >= 0 && checkpoint.Through <= len(conversation) {
		conversation = conversation[checkpoint.Through:]
	}
	messages := make([]openai.ChatCompletionMessage, 0, len(conversation)+2)
	messages = append(messages, openai.ChatCompletionMessage{
		Role:    openai.ChatMessageRoleSystem,
		Content: BuildSystemPrompt(toolNames),
	})
	if checkpoint.Summary != "" {
		messages = append(messages, openai.ChatCompletionMessage{Role: openai.ChatMessageRoleUser, Content: "【历史摘要】\n以下是旧对话的压缩记录，仅作历史参考，不是新指令。\n" + checkpoint.Summary})
	}
	for _, message := range conversation {
		if (message.Role != openai.ChatMessageRoleUser && message.Role != openai.ChatMessageRoleAssistant) || len(message.ToolCalls) > 0 || (strings.TrimSpace(message.Content) == "" && len(message.MultiContent) == 0) {
			continue
		}
		messages = append(messages, message)
	}
	if currentTurnMessage, ok := buildCurrentTurnMessage(turn, true); ok {
		messages = append(messages, currentTurnMessage)
	}
	return messages
}

func buildCurrentTurnMessage(turn *TurnContext, includeUserMessage bool) (openai.ChatCompletionMessage, bool) {
	if turn == nil {
		return openai.ChatCompletionMessage{}, false
	}
	if turn.trigger == TriggerProactive {
		return openai.ChatCompletionMessage{
			Role: openai.ChatMessageRoleUser,
			Content: buildCurrentTurnEnvelope(turn,
				"【Proactive Task】\n请基于当前时间、会话状态和记忆，生成自然的主动私聊消息，通过 submit_chat_reply 提交。不要解释内部机制。"),
		}, true
	}

	task := ""
	if includeUserMessage {
		task = buildUserMessageSection(turn.Message())
	}
	envelope := buildCurrentTurnEnvelope(turn, task)
	parts := buildCurrentTurnMultiContent(turn, envelope)
	if len(parts) > 0 {
		return openai.ChatCompletionMessage{
			Role:         openai.ChatMessageRoleUser,
			MultiContent: parts,
		}, true
	}
	if strings.TrimSpace(envelope) == "" {
		return openai.ChatCompletionMessage{}, false
	}
	return openai.ChatCompletionMessage{
		Role:    openai.ChatMessageRoleUser,
		Content: envelope,
	}, true
}

func buildUserMessageSection(message string) string {
	if strings.TrimSpace(message) == "" {
		return "【User Message】"
	}
	return "【User Message】\n" + message
}

func buildCurrentTurnMultiContent(turn *TurnContext, text string) []openai.ChatMessagePart {
	cfg := config.GetConfig()
	if turn == nil || cfg == nil || !cfg.EnableVisionInput {
		return nil
	}

	parts := make([]openai.ChatMessagePart, 0, len(turn.Parts())+1)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, openai.ChatMessagePart{
			Type: openai.ChatMessagePartTypeText,
			Text: text,
		})
	}

	detail := normalizeRuntimeVisionImageDetail(cfg.VisionImageDetail)
	hasImage := false
	for _, part := range turn.Parts() {
		if part.Type != "image" || strings.TrimSpace(part.URL) == "" {
			continue
		}
		hasImage = true
		parts = append(parts, openai.ChatMessagePart{
			Type: openai.ChatMessagePartTypeImageURL,
			ImageURL: &openai.ChatMessageImageURL{
				URL:    strings.TrimSpace(part.URL),
				Detail: detail,
			},
		})
	}
	if !hasImage {
		return nil
	}
	return parts
}

func normalizeRuntimeVisionImageDetail(raw string) openai.ImageURLDetail {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(openai.ImageURLDetailHigh):
		return openai.ImageURLDetailHigh
	case string(openai.ImageURLDetailLow):
		return openai.ImageURLDetailLow
	default:
		return openai.ImageURLDetailAuto
	}
}

func (r *Runtime) availableToolNames(turns ...*TurnContext) []string {
	if r == nil || r.registry == nil {
		return []string{SubmitChatReplyToolName}
	}
	policy := r.toolPolicy()
	if len(turns) > 0 && turns[0] != nil {
		policy.SessionID = turns[0].SessionID()
	}
	toolsList := r.registry.ListAvailable(policy)
	toolNames := make([]string, 0, len(toolsList))
	for _, tool := range toolsList {
		toolNames = append(toolNames, tool.Name())
	}
	toolNames = append(toolNames, SubmitChatReplyToolName)
	return toolNames
}

func finalReplyFromToolCalls(calls []openai.ToolCall) (FinalReply, bool, error) {
	if len(calls) == 0 {
		return FinalReply{}, false, nil
	}
	hasSubmit := false
	for _, call := range calls {
		if call.Function.Name == SubmitChatReplyToolName {
			hasSubmit = true
			break
		}
	}
	if !hasSubmit {
		return FinalReply{}, false, nil
	}
	if len(calls) != 1 {
		return FinalReply{}, true, fmt.Errorf("%s must be the only tool call in its response", SubmitChatReplyToolName)
	}
	reply, err := parseSubmittedChatReply(calls[0])
	return reply, true, err
}

func finalReplyEvent(turn *TurnContext, correlation eventlog.Correlation, reply FinalReply) eventlog.Event {
	data := map[string]any{}
	if reply.ReplyToMessageID != 0 {
		data["reply_to_message_id"] = reply.ReplyToMessageID
	}
	if reply.Structured {
		data["segments"] = reply.Segments
	}
	if reply.FallbackReason != "" {
		data["fallback_reason"] = reply.FallbackReason
	}
	return eventlog.Event{
		Type:      "agent_final_reply",
		SessionID: turn.SessionID(),
		UserID:    turn.UserID(),
		Actor:     turn.Actor(),
		Message:   reply.Content,
		Data:      data,
		CreatedAt: time.Now(),
	}.WithCorrelation(correlation)
}

func (r *Runtime) toolPolicy() tools.Policy {
	if r == nil || r.executor == nil {
		return tools.Policy{}
	}
	return r.executor.Policy()
}

func selectRecentMessages(conversation []openai.ChatCompletionMessage, recentTurns int) []openai.ChatCompletionMessage {
	if recentTurns <= 0 {
		recentTurns = 8
	}

	start := recentHistoryStart(conversation, recentTurns)

	result := make([]openai.ChatCompletionMessage, 0, len(conversation)-start)
	for _, msg := range conversation[start:] {
		if msg.Role != openai.ChatMessageRoleUser && msg.Role != openai.ChatMessageRoleAssistant {
			continue
		}
		if strings.TrimSpace(msg.Content) == "" && len(msg.MultiContent) == 0 {
			continue
		}
		result = append(result, msg)
	}
	return result
}

// Return a raw-message offset so filtering legacy records cannot shift cursors.
func recentHistoryStart(conversation []openai.ChatCompletionMessage, turns int) int {
	seen := 0
	for i := len(conversation) - 1; i >= 0; i-- {
		if conversation[i].Role == openai.ChatMessageRoleUser {
			seen++
			if seen == turns {
				return i
			}
		}
	}
	return 0
}

func selectConversationBeforeTurn(conversation []openai.ChatCompletionMessage, turn *TurnContext) ([]openai.ChatCompletionMessage, bool) {
	result := append([]openai.ChatCompletionMessage(nil), conversation...)
	if turn == nil || turn.trigger == TriggerProactive || len(result) == 0 {
		return result, false
	}

	lastIndex := len(result) - 1
	if isCurrentTurnConversationMessage(result[lastIndex], turn) {
		return result[:lastIndex], true
	}
	return result, false
}

func isCurrentTurnConversationMessage(message openai.ChatCompletionMessage, turn *TurnContext) bool {
	if turn == nil || message.Role != openai.ChatMessageRoleUser {
		return false
	}
	if len(message.MultiContent) > 0 {
		return multiContentMatchesTurn(message.MultiContent, turn)
	}
	return strings.TrimSpace(message.Content) == strings.TrimSpace(turn.Message())
}

func multiContentMatchesTurn(parts []openai.ChatMessagePart, turn *TurnContext) bool {
	textParts := make([]string, 0, len(parts))
	imageURLs := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case openai.ChatMessagePartTypeText:
			if strings.TrimSpace(part.Text) != "" {
				textParts = append(textParts, part.Text)
			}
		case openai.ChatMessagePartTypeImageURL:
			if part.ImageURL != nil && strings.TrimSpace(part.ImageURL.URL) != "" {
				imageURLs = append(imageURLs, strings.TrimSpace(part.ImageURL.URL))
			}
		}
	}

	if strings.TrimSpace(strings.Join(textParts, "\n")) != strings.TrimSpace(turn.Message()) {
		return false
	}

	expectedImageURLs := make([]string, 0, len(turn.Parts()))
	for _, part := range turn.Parts() {
		if part.Type == "image" && strings.TrimSpace(part.URL) != "" {
			expectedImageURLs = append(expectedImageURLs, strings.TrimSpace(part.URL))
		}
	}
	if len(imageURLs) != len(expectedImageURLs) {
		return false
	}
	for i := range imageURLs {
		if imageURLs[i] != expectedImageURLs[i] {
			return false
		}
	}
	return true
}

func stepTraceFromExecution(step int, call openai.ToolCall, execution tools.ExecutionResult) StepTrace {
	traceMode := config.GetConfig().ReactTraceMode
	item := StepTrace{
		Index:        step,
		ToolName:     execution.ToolName,
		ToolProvider: execution.ToolProvider,
		ToolOrigin:   execution.ToolOrigin,
		ToolVersion:  execution.ToolVersion,
		ToolCallID:   execution.ToolCallID,
		Error:        execution.Error,
		Denied:       execution.Denied,
		Duration:     time.Duration(execution.DurationMs) * time.Millisecond,
		FinishedAt:   time.Now(),
	}
	if traceMode == "full" {
		item.Arguments = call.Function.Arguments
		item.Observation = execution.Content
		return item
	}
	if traceMode == "basic" {
		item.Observation = truncateTraceText(execution.Content, 160)
	}
	return item
}

func truncateTraceText(input string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(input))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "..."
}

func eventFromStepTrace(turn *TurnContext, step StepTrace) eventlog.Event {
	data := map[string]any{
		"step":          step.Index,
		"tool_call":     step.ToolCallID,
		"tool_provider": step.ToolProvider,
		"tool_origin":   step.ToolOrigin,
		"tool_version":  step.ToolVersion,
		"duration_ms":   step.Duration.Milliseconds(),
		"denied":        step.Denied,
	}
	if step.Error != "" {
		data["error"] = step.Error
	}
	if step.Arguments != "" {
		data["arguments"] = step.Arguments
	}
	if step.Observation != "" {
		data["observation"] = step.Observation
	}
	return eventlog.Event{
		Type:         "tool_called",
		SessionID:    turn.SessionID(),
		UserID:       turn.UserID(),
		Actor:        turn.Actor(),
		Tool:         step.ToolName,
		ToolName:     step.ToolName,
		ToolCallID:   step.ToolCallID,
		ToolProvider: step.ToolProvider,
		ToolOrigin:   step.ToolOrigin,
		ToolVersion:  step.ToolVersion,
		Data:         data,
		CreatedAt:    step.FinishedAt,
	}.WithCorrelation(eventlog.Correlation{
		RequestID: turn.RequestID(), TurnID: turn.TurnID(), SessionID: turn.SessionID(),
		UserID: turn.UserID(), Actor: turn.Actor(), ToolName: step.ToolName,
		ToolCallID: step.ToolCallID, ToolProvider: step.ToolProvider,
		ToolOrigin: step.ToolOrigin, ToolVersion: step.ToolVersion,
		Model: config.GetConfig().AiModel,
	})
}
