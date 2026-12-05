package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/state"
	"project-yume/internal/tools"
	toolsession "project-yume/internal/tools/session"
)

type finalReplyProvider struct {
	requests  []openai.ChatCompletionRequest
	respond   func(context.Context, int) (openai.ChatCompletionMessage, error)
	responses map[int]openai.ChatCompletionResponse
}

func (p *finalReplyProvider) Name() string { return "final-reply-test" }
func (p *finalReplyProvider) Complete(ctx context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	request.Messages = append([]openai.ChatCompletionMessage(nil), request.Messages...)
	p.requests = append(p.requests, request)
	if response, ok := p.responses[len(p.requests)]; ok {
		return response, nil
	}
	message, err := p.respond(ctx, len(p.requests))
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: message}}}, err
}

func newFinalReplyTestRuntime(t *testing.T, provider *finalReplyProvider, maxSteps int) (*Runtime, *TurnContext) {
	t.Helper()
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.EnableStyleObservation, cfg.EnableStyleLearning = false, false
	cfg.EnableSkills, cfg.EnableEmotionalMemory = false, false
	cfg.ContextWindowTokens, cfg.AiMaxTokens = 32768, 512
	cfg.ContextCompactRatio = .8
	cfg.AiReplyModel = "reply-test"
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
	orchestrator, err := llm.NewOrchestrator([]llm.Provider{provider}, nil)
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewRegistry()
	registry.MustRegister(toolsession.NewGetStateTool())
	executor := tools.NewExecutor(registry, tools.Policy{}, time.Second)
	runtime := NewRuntimeWithOrchestrator(registry, executor, Budget{MaxSteps: maxSteps, TotalTimeout: 5 * time.Second}, orchestrator)
	turn := NewTurnContext(TurnInput{SessionID: "private:881122", UserID: 881122, Message: "你在干嘛", ChatType: 1})
	return runtime, turn
}

func submittedReplyMessage(arguments string) openai.ChatCompletionMessage {
	return openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{
		ID: "submit-final", Type: openai.ToolTypeFunction,
		Function: openai.FunctionCall{Name: SubmitChatReplyToolName, Arguments: arguments},
	}}}
}

func TestRuntimeSubmitsModelSegmentsWithoutExtraCompletion(t *testing.T) {
	provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return submittedReplyMessage(`{"segments":[{"text":"第一段\n保留换行 $x+y$"},{"text":"你呢？"}]}`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 1 || provider.requests[0].ToolChoice != "auto" {
		t.Fatalf("normal submission added a request or used incompatible tool choice: %+v", provider.requests)
	}
	if !result.ShouldSend || !result.FinalReply.Structured || result.FinalReply.FallbackReason != "" ||
		len(result.FinalReply.Segments) != 2 || result.FinalReply.Segments[0].Text != "第一段\n保留换行 $x+y$" {
		t.Fatalf("model boundaries were changed: %+v", result)
	}
}

func TestRuntimeSubmitsShortPlainTextWithoutSecondCompletion(t *testing.T) {
	provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return openai.ChatCompletionMessage{Role: "assistant", Content: "刚看完一集"}, nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 1 || !result.ShouldSend || !result.FinalReply.Structured ||
		len(result.FinalReply.Segments) != 1 || result.FinalReply.Content != "刚看完一集" ||
		result.FinalReply.FallbackReason != "single_segment_fast_path" {
		t.Fatalf("short draft did not take the direct path: requests=%d result=%+v", len(provider.requests), result)
	}
}

func TestRuntimeUsesDraftLengthAndBoundaryGate(t *testing.T) {
	tests := []struct {
		name         string
		draft        string
		wantRequests int
	}{
		{name: "one short rune", draft: "好", wantRequests: 1},
		{name: "short number", draft: "1", wantRequests: 1},
		{name: "exactly thirty runes", draft: strings.Repeat("好", directReplyMaxRunes), wantRequests: 1},
		{name: "terminal punctuation", draft: "刚看完。", wantRequests: 1},
		{name: "over thirty runes", draft: strings.Repeat("好", directReplyMaxRunes+1), wantRequests: 2},
		{name: "single internal space", draft: "刚看完 一集", wantRequests: 2},
		{name: "middle sentence boundary", draft: "第一件事。第二件事", wantRequests: 2},
		{name: "complex formula", draft: "$x+y$", wantRequests: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
				if index == 1 {
					return openai.ChatCompletionMessage{Role: "assistant", Content: test.draft}, nil
				}
				arguments, _ := json.Marshal(submittedChatReply{Segments: []ReplySegment{{Text: test.draft}}})
				return submittedReplyMessage(string(arguments)), nil
			}}
			runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil {
				t.Fatal(err)
			}
			if len(provider.requests) != test.wantRequests || !result.ShouldSend || len(result.FinalReply.Segments) != 1 {
				t.Fatalf("boundary gate mismatch: requests=%d result=%+v", len(provider.requests), result)
			}
		})
	}
}

func TestRuntimeGatesSingleSubmittedSegmentButAcceptsSubmittedSegments(t *testing.T) {
	for _, test := range []struct {
		name         string
		arguments    string
		wantRequests int
		wantSegments int
	}{
		{
			name:         "single complex submission",
			arguments:    `{"segments":[{"text":"第一件事。第二件事"}]}`,
			wantRequests: 2,
			wantSegments: 2,
		},
		{
			name:         "already segmented submission",
			arguments:    `{"segments":[{"text":"第一件事。"},{"text":"第二件事"}]}`,
			wantRequests: 1,
			wantSegments: 2,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
				if index == 1 {
					return submittedReplyMessage(test.arguments), nil
				}
				return submittedReplyMessage(`{"segments":[{"text":"第一件事。"},{"text":"第二件事"}]}`), nil
			}}
			runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil {
				t.Fatal(err)
			}
			if len(provider.requests) != test.wantRequests || len(result.FinalReply.Segments) != test.wantSegments {
				t.Fatalf("submitted reply gate mismatch: requests=%d result=%+v", len(provider.requests), result)
			}
			if test.wantRequests == 2 {
				if len(provider.requests[1].Messages) != 2 {
					t.Fatalf("segmentation request was not draft-only: %+v", provider.requests[1].Messages)
				}
				choice, ok := provider.requests[1].ToolChoice.(openai.ToolChoice)
				if !ok || choice.Function.Name != SubmitChatReplyToolName {
					t.Fatal("segmentation request did not force submit_chat_reply")
				}
			}
		})
	}
}

func TestRuntimePreservesSubmissionMetadataAcrossSegmentation(t *testing.T) {
	provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
		if index == 1 {
			return submittedReplyMessage(`{"reply_to_message_id":77,"segments":[{"text":"第一件事。 第二件事","mentions":[12345]}]}`), nil
		}
		return submittedReplyMessage(`{"segments":[{"text":"第一件事。"},{"text":"第二件事"}]}`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 || result.FinalReply.ReplyToMessageID != 77 ||
		len(result.FinalReply.Segments) != 2 || !reflect.DeepEqual(result.FinalReply.Segments[0].Mentions, []int64{12345}) {
		t.Fatalf("submission metadata was lost during segmentation: %+v", result.FinalReply)
	}
}

func TestRuntimeSegmentsShortPlainTextWhenReasoningRequiresSegments(t *testing.T) {
	tests := []struct {
		name      string
		reasoning string
		draft     string
	}{
		{
			name:      "numbered range",
			reasoning: "简单闲聊回复，不需要工具。保持角色口吻，分1-2段。",
			draft:     "刚刷完一集番，正瘫在椅子上不想动 这会儿快八点十分了，你呢，codex那边改完没有呀",
		},
		{
			name:      "keep segmented",
			reasoning: "用户说codex差不多改完了。我该顺着接话，问问改得怎么样，有没有看改动。保持分段，不超过3段，短。",
			draft:     "差不多改完那就去瞅一眼吧，别它改了啥你都不知道 尤其是群聊那块，得实际跑一下才知道稳不稳 看完要是没大问题，今晚就真能歇了",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
				if index == 1 {
					return openai.ChatCompletionMessage{
						Role:             "assistant",
						Content:          test.draft,
						ReasoningContent: test.reasoning,
					}, nil
				}
				parts := strings.SplitN(test.draft, " ", 2)
				arguments, _ := json.Marshal(submittedChatReply{Segments: []ReplySegment{{Text: parts[0]}, {Text: parts[1]}}})
				return submittedReplyMessage(string(arguments)), nil
			}}
			runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil {
				t.Fatal(err)
			}
			if len(provider.requests) != 2 || !result.ShouldSend || result.FinalReply.FallbackReason != "" || len(result.FinalReply.Segments) != 2 {
				t.Fatalf("reasoning segmentation hint was ignored: requests=%d result=%+v", len(provider.requests), result)
			}
			if payload := provider.requests[1].Messages[1].Content; !strings.Contains(payload, test.draft) {
				t.Fatalf("segmentation request lost draft: %q", payload)
			}
		})
	}
}

func TestRuntimeKeepsFastPathWhenReasoningExplicitlyRequestsOneSegment(t *testing.T) {
	provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return openai.ChatCompletionMessage{
			Role:             "assistant",
			Content:          "刚看完一集",
			ReasoningContent: "这是短短一句，不分段，单段回复即可。",
		}, nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 1 || len(result.FinalReply.Segments) != 1 ||
		result.FinalReply.FallbackReason != "single_segment_fast_path" {
		t.Fatalf("single-segment reasoning unnecessarily added a request: requests=%d result=%+v", len(provider.requests), result)
	}
}

func TestRuntimeSegmentsComplexPlainTextWithDraftOnlyRequest(t *testing.T) {
	provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
		if index == 1 {
			return openai.ChatCompletionMessage{Role: "assistant", Content: "第一件事。第二件事"}, nil
		}
		return submittedReplyMessage(`{"segments":[{"text":"第一件事。"},{"text":"第二件事"}]}`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	state.GetManager().RecordUserTurn(turn.SessionID(), openai.ChatCompletionMessage{Role: "user", Content: "OLD-HISTORY-MUST-NOT-ENTER-SEGMENTATION"}, time.Now())
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 || len(result.FinalReply.Segments) != 2 {
		t.Fatalf("complex draft segmentation failed: requests=%d result=%+v", len(provider.requests), result)
	}
	request := provider.requests[1]
	if len(request.Messages) != 2 || len(request.Tools) != 1 || request.Tools[0].Function.Name != SubmitChatReplyToolName {
		t.Fatalf("segmentation request was not isolated: %+v", request)
	}
	choice, ok := request.ToolChoice.(openai.ToolChoice)
	if !ok || choice.Function.Name != SubmitChatReplyToolName {
		t.Fatal("segmentation request did not force final submission")
	}
	payload := request.Messages[0].Content + request.Messages[1].Content
	if strings.Contains(payload, "OLD-HISTORY-MUST-NOT-ENTER-SEGMENTATION") || !strings.Contains(payload, "第一件事。第二件事") {
		t.Fatalf("segmentation request leaked history or lost draft: %q", payload)
	}
}

func TestRuntimeCanUseBusinessToolBeforeFinalSubmission(t *testing.T) {
	provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
		if index == 1 {
			return openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "read-state", Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{Name: "get_session_state", Arguments: `{}`}}}}, nil
		}
		return submittedReplyMessage(`{"segments":[{"text":"刚刚在看项目"}]}`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 2)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 || len(result.Trace.Steps) != 1 || result.Trace.Steps[0].ToolName != "get_session_state" {
		t.Fatalf("business-tool flow changed: %+v", result)
	}
	if err := llm.ValidateToolCallHistory(provider.requests[1].Messages); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeCorrectsPlainTextOnceEvenAtStepLimit(t *testing.T) {
	provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
		if index == 1 {
			return openai.ChatCompletionMessage{Role: "assistant", Content: "刚看完一集\n你呢？"}, nil
		}
		return submittedReplyMessage(`{"segments":[{"text":"刚看完一集"},{"text":"你呢？"}]}`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 || !result.FinalReply.Structured || result.FinalReply.FallbackReason != "" || len(result.FinalReply.Segments) != 2 {
		t.Fatalf("correction did not produce model segments: %+v", result)
	}
	request := provider.requests[1]
	choice, ok := request.ToolChoice.(openai.ToolChoice)
	if !ok || choice.Function.Name != SubmitChatReplyToolName || len(request.Tools) != 1 || request.Tools[0].Function.Name != SubmitChatReplyToolName {
		t.Fatalf("correction can execute other tools: %+v", request)
	}
	if !strings.Contains(request.Messages[len(request.Messages)-1].Content, `刚看完一集\n你呢？`) {
		t.Fatal("correction lost the original draft")
	}
}

func TestRuntimeFallsBackToOriginalDraftAfterFailedCorrection(t *testing.T) {
	for _, mode := range []string{"plain text", "provider error", "wrong tool", "invalid arguments", "invalid call id"} {
		t.Run(mode, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
				if index == 1 {
					return openai.ChatCompletionMessage{Role: "assistant", Content: "<think>隐藏推理</think>第一段\n第二段。第三段！第四段"}, nil
				}
				switch mode {
				case "provider error":
					return openai.ChatCompletionMessage{}, errors.New("provider unavailable")
				case "wrong tool":
					return openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "unexpected", Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{Name: "get_session_state", Arguments: `{}`}}}}, nil
				case "invalid arguments":
					return submittedReplyMessage(`{"segments":[]}`), nil
				case "invalid call id":
					message := submittedReplyMessage(`{"segments":[{"text":"discarded"}]}`)
					message.ToolCalls[0].ID = ""
					return message, nil
				default:
					return openai.ChatCompletionMessage{Role: "assistant", Content: "discarded replacement"}, nil
				}
			}}
			runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil {
				t.Fatal(err)
			}
			want := []ReplySegment{{Text: "第一段"}, {Text: "第二段。"}, {Text: "第三段！\n第四段"}}
			if len(provider.requests) != 2 || !result.ShouldSend || !result.FinalReply.Structured ||
				result.FinalReply.FallbackReason == "" || !reflect.DeepEqual(result.FinalReply.Segments, want) || len(result.Trace.Steps) != 0 {
				t.Fatalf("fallback changed the draft, looped or executed a tool: %+v", result)
			}
			last := result.Events[len(result.Events)-1]
			if last.Type != "agent_final_reply" || last.Data["fallback_reason"] != result.FinalReply.FallbackReason {
				t.Fatal("fallback was not recorded in the final reply event")
			}
		})
	}
}

func TestRuntimeDoesNotSendFallbackAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
		if index == 1 {
			return openai.ChatCompletionMessage{Role: "assistant", Content: "旧的回复草稿\n第二段"}, nil
		}
		cancel()
		return openai.ChatCompletionMessage{}, context.Canceled
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(ctx, turn)
	if !errors.Is(err, context.Canceled) || result.ShouldSend {
		t.Fatalf("cancelled draft was allowed to send: %+v %v", result, err)
	}
}

func TestFallbackRecoversPlainFunctionArgumentsWithoutShowingJSON(t *testing.T) {
	reply := fallbackChatReply(`{"segments":[{"text":"第一段\n保留换行"},{"text":"第二段"}]}`, "correction_missing_submission")
	if len(reply.Segments) != 2 || reply.Segments[0].Text != "第一段\n保留换行" || strings.Contains(reply.Content, "segments") {
		t.Fatalf("function envelope leaked: %+v", reply)
	}
}

func TestRuntimePreservesIndentedCodeWhenFallingBack(t *testing.T) {
	const code = "    echo hello!\n    echo next\n"
	provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return openai.ChatCompletionMessage{Role: "assistant", Content: "<think>hidden</think>" + code}, nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil || len(result.FinalReply.Segments) != 1 || result.FinalReply.Segments[0].Text != code {
		t.Fatalf("code indentation or whitespace changed: %+v %v", result, err)
	}
}

func TestRuntimeRecoversEmptyResponsesOnce(t *testing.T) {
	for _, first := range []string{"missing choices", "blank content", "thinking only"} {
		for _, recovery := range []string{"tool", "plain text", "still empty"} {
			t.Run(first+"/"+recovery, func(t *testing.T) {
				empty := openai.ChatCompletionResponse{Usage: openai.Usage{CompletionTokens: 143}}
				if first != "missing choices" {
					content := "   "
					if first == "thinking only" {
						content = "<think>internal reasoning</think>"
					}
					empty.Choices = []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: content}, FinishReason: openai.FinishReasonStop}}
				}
				provider := &finalReplyProvider{responses: map[int]openai.ChatCompletionResponse{1: empty}, respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
					if index != 2 {
						return openai.ChatCompletionMessage{}, errors.New("unexpected repeated recovery")
					}
					if recovery == "plain text" {
						return openai.ChatCompletionMessage{Role: "assistant", Content: "刚看完一集"}, nil
					}
					return submittedReplyMessage(`{"segments":[{"text":"刚看完一集"},{"text":"你呢？"}]}`), nil
				}}
				if recovery == "still empty" {
					provider.responses[2] = empty
				}
				runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
				config.GetConfig().AiMaxTokens = 2048
				result, err := runtime.RunTurn(context.Background(), turn)
				if len(provider.requests) != 2 {
					t.Fatalf("recovery must make exactly one additional request, got %d", len(provider.requests))
				}
				request := provider.requests[1]
				choice, ok := request.ToolChoice.(openai.ToolChoice)
				if !ok || choice.Function.Name != SubmitChatReplyToolName || len(request.Tools) != 1 {
					t.Fatal("empty-response recovery was not restricted to final submission")
				}
				if err := llm.ValidateToolCallHistory(request.Messages); err != nil {
					t.Fatal(err)
				}
				if recovery == "still empty" {
					if !errors.Is(err, ErrEmptyModelResponse) || result.ShouldSend ||
						!strings.Contains(err.Error(), "completion_tokens=143") || !strings.Contains(err.Error(), "max_tokens=1024") {
						t.Fatalf("empty recovery fabricated a reply or lost diagnostics: %+v %v", result, err)
					}
					return
				}
				wantSegments := 2
				if recovery == "plain text" {
					wantSegments = 1
				}
				if err != nil || !result.ShouldSend || !result.FinalReply.Structured || len(result.FinalReply.Segments) != wantSegments {
					t.Fatalf("empty response recovery failed: %+v %v", result, err)
				}
				if (result.FinalReply.FallbackReason != "") != (recovery == "plain text") {
					t.Fatal("rule fallback was not correctly recorded")
				}
			})
		}
	}
}

func TestEmptyResponseRecoveryKeepsCompletedToolResults(t *testing.T) {
	sm := state.GetManager()
	provider := &finalReplyProvider{responses: map[int]openai.ChatCompletionResponse{2: {}}, respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
		if index == 1 {
			return openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "state-before-empty", Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{Name: "get_session_state", Arguments: `{}`}}}}, nil
		}
		return submittedReplyMessage(`{"segments":[{"text":"已经看过当前会话了"}]}`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 2)
	sm.RecordUserTurn(turn.SessionID(), openai.ChatCompletionMessage{Role: "user", Content: "OLD-HISTORY-MUST-BE-COMPACTED"}, time.Now())
	for i := 0; i < 4; i++ {
		sm.RecordUserTurn(turn.SessionID(), openai.ChatCompletionMessage{Role: "user", Content: fmt.Sprintf("recent-user-%d", i)}, time.Now())
		sm.RecordAssistantTurn(turn.SessionID(), fmt.Sprintf("recent-assistant-%d", i), time.Now(), false)
	}
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil || len(provider.requests) != 3 || len(result.Trace.Steps) != 1 || !result.ShouldSend {
		t.Fatalf("completed tools were lost or replayed: %+v %v", result, err)
	}
	if err := llm.ValidateToolCallHistory(provider.requests[2].Messages); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range provider.requests[2].Messages {
		if strings.Contains(message.Content, "OLD-HISTORY-MUST-BE-COMPACTED") {
			t.Fatal("empty recovery replayed old history")
		}
		if message.Role == "tool" && message.ToolCallID == "state-before-empty" {
			found = true
		}
	}
	if !found {
		t.Fatal("recovery lost the completed tool result")
	}
}

func TestRuntimeRecoversEmptyResponseWithDeepSeekProtocolTrailer(t *testing.T) {
	provider := &finalReplyProvider{responses: map[int]openai.ChatCompletionResponse{1: {}}, respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return submittedReplyMessage(`{"segments":[{"text":"第一段"},{"text":"第二段"}]}</think><｜DSML｜calls><｜DSML｜invokename="submit_chat_reply"><｜DSML｜parametername="segments"string="false">[{"text":"ignored"}]</｜DSML｜parameter></｜DSML｜invoke></｜DSML｜calls>`), nil
	}}
	runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil || len(provider.requests) != 2 || !result.ShouldSend || result.FinalReply.Content != "第一段\n第二段" || result.FinalReply.FallbackReason != "" {
		t.Fatalf("recorded empty-then-DSML response shape failed: %+v %v", result, err)
	}
}

func TestRuntimeReportsRecoveryFailuresWithoutCallingThemEmpty(t *testing.T) {
	for _, mode := range []string{"invalid arguments", "provider error", "invalid call id"} {
		t.Run(mode, func(t *testing.T) {
			wantError := "requires 1-3 segments"
			provider := &finalReplyProvider{responses: map[int]openai.ChatCompletionResponse{1: {}}, respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
				switch mode {
				case "provider error":
					wantError = "provider unavailable"
					return openai.ChatCompletionMessage{}, errors.New(wantError)
				case "invalid call id":
					wantError = "invalid tool call response"
					message := submittedReplyMessage(`{"segments":[{"text":"hello"}]}`)
					message.ToolCalls[0].ID = ""
					return message, nil
				default:
					return submittedReplyMessage(`{"segments":[]}`), nil
				}
			}}
			runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
			result, err := runtime.RunTurn(context.Background(), turn)
			if err == nil || !strings.Contains(err.Error(), wantError) || errors.Is(err, ErrEmptyModelResponse) || result.ShouldSend || len(provider.requests) != 2 {
				t.Fatalf("recovery lost its original error: %+v %v", result, err)
			}
		})
	}
}
