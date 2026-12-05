package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/llm"
)

func TestValidateDraftSegmentation(t *testing.T) {
	for _, tt := range []struct {
		name, draft string
		texts       []string
		valid       bool
	}{
		{"single unchanged", "甲 乙", []string{"甲 乙"}, true},
		{"single outer whitespace", "\n 甲 乙\n", []string{"甲 乙 "}, true},
		{"single added blank line", "甲 乙", []string{"甲\n\n乙"}, false},
		{"single removed space", "甲 乙", []string{"甲乙"}, false},
		{"multiple boundary space", "甲 乙", []string{"甲", "乙"}, true},
		{"multiple boundary newline", "甲\n\n乙", []string{"甲", "乙"}, true},
		{"multiple exact", "甲乙", []string{"甲", "乙"}, true},
		{"added internal space", "甲乙丙", []string{"甲 乙", "丙"}, false},
		{"added internal newline", "甲乙丙", []string{"甲\n乙", "丙"}, false},
		{"removed internal space", "甲 乙 丙", []string{"甲乙", "丙"}, false},
		{"missing suffix", "甲乙丙", []string{"甲", "乙"}, false},
		{"reordered", "甲乙", []string{"乙", "甲"}, false},
		{"code preserved", "说明\n\n    echo hello\n    echo next\n", []string{"说明", "    echo hello\n    echo next\n"}, true},
		{"code changed", "说明\n\n    echo hello\n    echo next\n", []string{"说明", "    echo hello\n echo next\n"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reply := FinalReply{}
			for _, text := range tt.texts {
				reply.Segments = append(reply.Segments, ReplySegment{Text: text})
			}
			if err := validateDraftSegmentation(tt.draft, reply); (err == nil) != tt.valid {
				t.Fatalf("validation=%v, want valid=%v", err, tt.valid)
			}
		})
	}
}

func TestRuntimeValidatesAndCorrectsSegmentation(t *testing.T) {
	const draft = "早上好呀 昨晚睡得怎么样"
	for _, mode := range []string{"corrected", "still invalid", "unchanged", "trimmed"} {
		t.Run(mode, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(_ context.Context, index int) (openai.ChatCompletionMessage, error) {
				if index == 1 {
					return openai.ChatCompletionMessage{Role: "assistant", Content: draft}, nil
				}
				texts := []string{"早上好呀\n\n昨晚睡得怎么样"}
				if mode == "unchanged" {
					texts = []string{draft}
				}
				if mode == "trimmed" {
					texts = []string{"\n" + draft + "\n"}
				}
				if index == 3 && mode == "corrected" {
					texts = []string{"早上好呀", "昨晚睡得怎么样"}
				}
				if index > 3 {
					t.Fatal("unbounded correction")
				}
				submission := submittedChatReply{}
				for _, text := range texts {
					submission.Segments = append(submission.Segments, ReplySegment{Text: text})
				}
				arguments, _ := json.Marshal(submission)
				return submittedReplyMessage(string(arguments)), nil
			}}
			runtime, turn := newFinalReplyTestRuntime(t, provider, 1)
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil || !result.ShouldSend {
				t.Fatalf("result=%+v error=%v", result, err)
			}
			wantRequests := 3
			if mode == "unchanged" || mode == "trimmed" {
				wantRequests = 2
				if result.FinalReply.Content != draft {
					t.Fatal("original text was not preserved")
				}
			}
			if len(provider.requests) != wantRequests {
				t.Fatalf("requests=%d want=%d", len(provider.requests), wantRequests)
			}
			if mode == "still invalid" {
				if result.FinalReply.FallbackReason != "segmentation_content_mismatch" || strings.Contains(result.FinalReply.Content, "\n\n") {
					t.Fatalf("invalid output accepted: %+v", result.FinalReply)
				}
			} else if result.FinalReply.FallbackReason != "" {
				t.Fatalf("unexpected fallback: %+v", result.FinalReply)
			}
			if wantRequests == 3 {
				req := provider.requests[2]
				if len(req.Messages) != 2 || len(req.Tools) != 1 || req.Tools[0].Function.Name != SubmitChatReplyToolName {
					t.Fatal("correction not isolated")
				}
				if err := llm.ValidateToolCallHistory(req.Messages); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(req.Messages[1].Content, "validation_error") || !strings.Contains(req.Messages[1].Content, draft) {
					t.Fatal("correction missing error or original draft")
				}
				if mode == "corrected" && len(result.FinalReply.Segments) != 2 {
					t.Fatal("corrected boundaries lost")
				}
			}
		})
	}
}
