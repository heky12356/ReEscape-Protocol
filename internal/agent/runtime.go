package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/eventlog"
	"project-yume/internal/llm"
	"project-yume/internal/llmcontent"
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
	background   *runtimeBackgroundTasks
	compactMu    sync.Mutex
	compactions  map[string]bool
}

type replyFinalizationMode uint8

func (r *Runtime) Orchestrator() *llm.Orchestrator { return r.orchestrator }

const (
	replyFinalizationOff replyFinalizationMode = iota
	replyRecovery
	replyDraftSegmentation
)

func NewRuntime(registry *tools.Registry, executor *tools.Executor, budget Budget) *Runtime {
	return NewRuntimeWithOrchestrator(registry, executor, budget, llm.NewDefaultOrchestrator())
}

func NewRuntimeWithOrchestrator(registry *tools.Registry, executor *tools.Executor, budget Budget, orchestrator *llm.Orchestrator) *Runtime {
	if orchestrator == nil {
		orchestrator = llm.NewDefaultOrchestrator()
	}
	runtime := &Runtime{
		registry:     registry,
		executor:     executor,
		budget:       budget,
		orchestrator: orchestrator,
		background:   newRuntimeBackgroundTasks(),
		compactions:  make(map[string]bool),
	}
	return runtime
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
		r.scheduleStyleObservation(turn, history)
	}
	toolPolicy := r.toolPolicy()
	toolPolicy.SessionID = turn.SessionID()
	openAITools := tools.ToOpenAIToolsWithPolicy(r.registry, toolPolicy)
	openAITools = append(openAITools, SubmitChatReplyTool())
	skillEvents := r.resolveSkillsForTurn(runCtx, turn)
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
	for _, event := range skillEvents {
		events = append(events, event.WithCorrelation(correlation))
	}
	scheduleManaged := false
	fallbackDraft := ""
	pendingSubmissionMetadata := FinalReply{}
	hasPendingSubmissionMetadata := false
	finalizationMode := replyFinalizationOff
	segmentationCorrectionAttempted := false
	// Review each complete draft once, before either the short-reply path or
	// segmentation. A rejected draft must never become a fallback send.
	review := func(draft string) (string, bool, error) {
		if turn.reviewDraft == nil {
			return draft, true, nil
		}
		// Retain the existing compatible-provider recovery for plain-text
		// submit_chat_reply envelopes, reviewing their body rather than JSON.
		if recovered, recoverErr := parseSubmittedChatReply(openai.ToolCall{Function: openai.FunctionCall{Arguments: draft}}); recoverErr == nil {
			draft = recovered.Content
			pendingSubmissionMetadata = recovered
			hasPendingSubmissionMetadata = true
		}
		turn.reviewEvidence = nil
		for _, m := range messages {
			if m.Role == "tool" {
				turn.reviewEvidence = append(turn.reviewEvidence, openai.ChatCompletionMessage{Role: "tool", Content: m.Content})
			}
		}
		return turn.reviewDraft(runCtx, turn, draft)
	}
	finishReply := func(reply FinalReply) TurnResult {
		if hasPendingSubmissionMetadata {
			reply = preserveSubmissionMetadata(reply, pendingSubmissionMetadata)
		}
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
		if turn.reviewDraft != nil {
			return finishReply(FinalReply{Content: fallbackDraft, Segments: []ReplySegment{{Text: fallbackDraft}}, Structured: true, FallbackReason: reason}), nil
		}
		return finishReply(fallbackChatReply(fallbackDraft, reason)), nil
	}
	// Finalization preserves the step limit while allowing one narrowly scoped
	// recovery or draft-segmentation request plus one content correction. These cannot use
	// business tools or replay the full conversation.
	for step := 0; step < budget.MaxSteps || finalizationMode != replyFinalizationOff; step++ {
		if err := runCtx.Err(); err != nil {
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		definitions := openAITools
		toolChoice := r.toolChoiceForStep(turn, step)
		maxTokens := cfg.AiMaxTokens
		temperature := cfg.AiTemperature
		if finalizationMode != replyFinalizationOff {
			definitions = []openai.Tool{SubmitChatReplyTool()}
			toolChoice = openai.ToolChoice{Type: openai.ToolTypeFunction, Function: openai.ToolFunction{Name: SubmitChatReplyToolName}}
			maxTokens = recoveryTokenBudget(cfg.AiMaxTokens)
			if finalizationMode == replyDraftSegmentation {
				maxTokens = segmentationTokenBudget(fallbackDraft, cfg.AiMaxTokens)
				temperature = .1
			}
			if estimateRequestTokens(messages, definitions) > requestContextBudget().hard {
				return fallbackReply("finalization_context_budget")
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
			MaxTokens:         maxTokens,
			Temperature:       temperature,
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
			if finalizationMode != replyFinalizationOff && strings.TrimSpace(fallbackDraft) != "" {
				return fallbackReply("finalization_failed")
			}
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		if len(resp.Choices) == 0 {
			err := emptyModelResponseError(resp, req.MaxTokens)
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizationMode != replyFinalizationOff {
				if fallbackDraft != "" {
					return fallbackReply("finalization_empty_response")
				}
				return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
			}
			messages = buildReplyRecoveryMessages(messages, turn)
			finalizationMode = replyRecovery
			continue
		}

		message := resp.Choices[0].Message
		if err := llm.ValidateToolCallResponse(messages, message); err != nil {
			err = fmt.Errorf("invalid tool call response: %w", err)
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizationMode != replyFinalizationOff && strings.TrimSpace(fallbackDraft) != "" {
				return fallbackReply("finalization_invalid_tool_call")
			}
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		}
		if finalReply, ok, err := finalReplyFromToolCalls(message.ToolCalls); err != nil {
			events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
			if finalizationMode != replyFinalizationOff && strings.TrimSpace(fallbackDraft) != "" {
				return fallbackReply("finalization_invalid_submission")
			}
			return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
		} else if ok {
			if finalizationMode != replyDraftSegmentation && turn.reviewDraft != nil {
				pendingSubmissionMetadata = finalReply
				hasPendingSubmissionMetadata = true
				draft, send, reviewErr := review(finalReply.Content)
				if reviewErr != nil || !send {
					return TurnResult{Handled: true, Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, reviewErr
				}
				// The reviewed body becomes the only segmentation source, including
				// model submissions that already contained multiple segments.
				finalReply.Content = draft
				finalReply.Segments = []ReplySegment{{Text: draft}}
				finalizationMode = replyFinalizationOff
			}
			if finalizationMode == replyDraftSegmentation {
				if err := validateDraftSegmentation(fallbackDraft, finalReply); err != nil {
					events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
					if segmentationCorrectionAttempted {
						return fallbackReply("segmentation_content_mismatch")
					}
					segmentationCorrectionAttempted = true
					messages = replySegmentationCorrectionMessages(fallbackDraft, finalReply, err)
					continue
				}
				if len(finalReply.Segments) == 1 {
					// Trimming is for comparison only; retain the original formatting.
					finalReply.Segments[0].Text = fallbackDraft
					finalReply.Content = fallbackDraft
				}
			}
			if finalizationMode == replyFinalizationOff && len(finalReply.Segments) == 1 {
				draft := finalReply.Segments[0].Text
				if directReply, direct := directSingleSegmentReply(draft, message.ReasoningContent); direct {
					if !hasPendingSubmissionMetadata {
						pendingSubmissionMetadata = finalReply
					}
					hasPendingSubmissionMetadata = true
					return finishReply(directReply), nil
				}
				if !hasPendingSubmissionMetadata {
					pendingSubmissionMetadata = finalReply
				}
				hasPendingSubmissionMetadata = true
				fallbackDraft = draft
				finalizationMode = replyDraftSegmentation
				messages = replyDraftSegmentationMessages(draft)
				continue
			}
			return finishReply(finalReply), nil
		}
		if finalizationMode != replyFinalizationOff {
			if len(message.ToolCalls) == 0 {
				reply := utils.StripThinkTags(message.Content)
				if strings.TrimSpace(reply) == "" {
					err := emptyModelResponseError(resp, req.MaxTokens)
					events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
					return TurnResult{Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
				}
				if finalizationMode == replyRecovery {
					var send bool
					reply, send, err = review(reply)
					if err != nil || !send {
						return TurnResult{Handled: true, Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
					}
					if directReply, direct := directSingleSegmentReply(reply, message.ReasoningContent); direct {
						return finishReply(directReply), nil
					}
					fallbackDraft = reply
					finalizationMode = replyDraftSegmentation
					messages = replyDraftSegmentationMessages(fallbackDraft)
					continue
				}
			}
			return fallbackReply("finalization_missing_submission")
		}
		if len(message.ToolCalls) == 0 {
			reply := utils.StripThinkTags(message.Content)
			if strings.TrimSpace(reply) == "" {
				err := emptyModelResponseError(resp, req.MaxTokens)
				events = appendLLMFailureEvent(&trace, events, turn, correlation, req, modelResult, err)
				messages = buildReplyRecoveryMessages(messages, turn)
				finalizationMode = replyRecovery
				continue
			}
			var send bool
			reply, send, err = review(reply)
			if err != nil || !send {
				return TurnResult{Handled: true, Trace: trace, Events: events, ScheduleManaged: scheduleManaged}, err
			}
			if directReply, direct := directSingleSegmentReply(reply, message.ReasoningContent); direct {
				return finishReply(directReply), nil
			}
			fallbackDraft = reply
			finalizationMode = replyDraftSegmentation
			messages = replyDraftSegmentationMessages(reply)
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
		if turn.frozenCheckpoint != nil {
			checkpoint = *turn.frozenCheckpoint
		}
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
	if turn == nil {
		return nil
	}
	message, _ := llmcontent.UserMessage(text, turn.Parts())
	return message.MultiContent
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

func preserveSubmissionMetadata(reply, metadata FinalReply) FinalReply {
	reply.ReplyToMessageID = metadata.ReplyToMessageID
	if len(reply.Segments) == 0 || len(metadata.Segments) == 0 {
		return reply
	}
	mentionCount := len(reply.Segments[0].Mentions) + len(metadata.Segments[0].Mentions)
	seen := make(map[int64]struct{}, mentionCount)
	mentions := make([]int64, 0, mentionCount)
	for _, userID := range append(append([]int64(nil), metadata.Segments[0].Mentions...), reply.Segments[0].Mentions...) {
		if _, exists := seen[userID]; exists {
			continue
		}
		seen[userID] = struct{}{}
		mentions = append(mentions, userID)
	}
	reply.Segments[0].Mentions = mentions
	return reply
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
		if source := llmcontent.ImageSource(part); source != "" {
			expectedImageURLs = append(expectedImageURLs, source)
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
