package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"project-yume/internal/llm"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

type participationProvider struct {
	arguments string
	request   openai.ChatCompletionRequest
}

func (p *participationProvider) Name() string { return "participation-test" }
func (p *participationProvider) Complete(_ context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.request = request
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "decision", Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: "choose_group_participation", Arguments: p.arguments}}}}}}}, nil
}

func TestParticipationToolAcceptsOnlyActualHumanTargets(t *testing.T) {
	for _, tc := range []struct {
		name, args             string
		participate, wantError bool
	}{{"silent", `{"participate":false,"target_sequence":0,"reason":"继续观察"}`, false, false}, {"join", `{"participate":true,"target_sequence":1,"reason":"可以接话"}`, true, false}, {"invented", `{"participate":true,"target_sequence":999,"reason":"虚构目标"}`, false, true}, {"self", `{"participate":true,"target_sequence":2,"reason":"自己接自己"}`, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &participationProvider{arguments: tc.args}
			o, _ := llm.NewOrchestrator([]llm.Provider{provider}, nil)
			events := []storage.GroupEvent{{Sequence: 1, UserID: 7, Role: "user", Text: "有人聊聊天吗", RawEvent: json.RawMessage(`{"secret_original":"原始协议不进判断提示"}`)}, {Sequence: 2, Role: "assistant", Text: "上一句"}}
			g := &GroupChatManager{}
			target, join, err := g.chooseParticipation(context.Background(), o, 42, events)
			if (err != nil) != tc.wantError || join != tc.participate {
				t.Fatal(join, err)
			}
			if join && target.Sequence != 1 {
				t.Fatal(target)
			}
			if strings.Contains(provider.request.Messages[1].Content, "secret_original") {
				t.Fatal("full original payload leaked into bounded decision input")
			}
			if len(provider.request.Tools) != 1 {
				t.Fatal("decision tool was not provided")
			}
		})
	}
}

func TestOneBotSegmentIDsAcceptNumbersAndSignedMessageReferences(t *testing.T) {
	for raw, want := range map[string]string{`123`: "123", `"123"`: "123", `-456`: "-456", `"all"`: "all", `true`: ""} {
		if got := decodeIncomingSegmentValue(json.RawMessage(raw)); got != want {
			t.Fatalf("decode %s = %q", raw, got)
		}
	}
}
