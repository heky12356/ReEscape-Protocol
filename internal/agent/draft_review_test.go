package agent

import (
	"context"
	"encoding/json"
	openai "github.com/sashabaranov/go-openai"
	"testing"
)

func TestReviewPrecedesAllDraftPaths(t *testing.T) {
	for _, kind := range []string{"plain", "structured-single", "structured-multiple", "recovered"} {
		for _, drop := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "-revise", true: "-drop"}[drop], func(t *testing.T) {
				provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
					if kind == "recovered" && index == 1 {
						return openai.ChatCompletionMessage{Role: "assistant"}, nil
					}
					if kind == "plain" || kind == "recovered" {
						return openai.ChatCompletionMessage{Role: "assistant", Content: "未经审查。你呢？"}, nil
					}
					texts := []ReplySegment{{Text: "未经审查。你呢？"}}
					if kind == "structured-multiple" {
						texts = []ReplySegment{{Text: "未经审查。"}, {Text: "你呢？"}}
					}
					args, _ := json.Marshal(submittedChatReply{Segments: texts})
					return submittedReplyMessage(string(args)), nil
				}}
				runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
				calls := 0
				turn.reviewDraft = func(_ context.Context, _ *TurnContext, draft string) (string, bool, error) {
					calls++
					return "审查通过。", !drop, nil
				}
				result, err := runtime.RunTurn(context.Background(), turn)
				if err != nil || calls != 1 || result.ShouldSend == drop {
					t.Fatalf("calls=%d result=%+v err=%v", calls, result, err)
				}
				if !drop && result.FinalReply.Content != "审查通过。" {
					t.Fatal("unreviewed draft sent", result.FinalReply)
				}
			})
		}
	}
}
