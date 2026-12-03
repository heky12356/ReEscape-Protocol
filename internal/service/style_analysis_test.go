package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/memory"
)

type styleAnalysisProvider struct {
	calls  int
	handle func(context.Context, openai.ChatCompletionRequest) (string, error)
}

func (p *styleAnalysisProvider) Name() string { return "style-test" }
func (p *styleAnalysisProvider) Complete(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.calls++
	content, err := p.handle(ctx, req)
	return openai.ChatCompletionResponse{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: content}, FinishReason: openai.FinishReasonStop}}}, err
}

func setupStyleAnalysis(t *testing.T, handle func(context.Context, openai.ChatCompletionRequest) (string, error)) (*llm.Orchestrator, *styleAnalysisProvider) {
	t.Helper()
	cfg := config.GetConfig()
	old := *cfg
	t.Cleanup(func() { *cfg = old })
	cfg.EnableStyleLearning, cfg.EnableStyleObservation = true, true
	cfg.StyleMinObservations, cfg.ContextWindowTokens = 3, 32768
	cfg.Character = t.Name()
	p := &styleAnalysisProvider{handle: handle}
	o, err := llm.NewOrchestrator([]llm.Provider{p}, map[llm.Task]string{llm.TaskMemory: "observer-test"})
	if err != nil {
		t.Fatal(err)
	}
	return o, p
}

func signalJSON(signals ...memory.StyleSignal) string {
	data, _ := json.Marshal(struct {
		Signals []memory.StyleSignal `json:"signals"`
	}{signals})
	return string(data)
}

func TestSemanticDailyObservationPromotionAndAutomaticRecall(t *testing.T) {
	o, p := setupStyleAnalysis(t, func(_ context.Context, req openai.ChatCompletionRequest) (string, error) {
		if req.Model != "observer-test" || len(req.Tools) != 0 {
			t.Fatal("wrong model or tools for observer")
		}
		var input struct {
			Current string `json:"current_user"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		return signalJSON(memory.StyleSignal{Kind: "observation", Key: "casual", Dimension: "tone", Rule: "轻松口语，短句交流", Example: "好耶", Source: input.Current, Confidence: .94}), nil
	})
	const uid = 887701
	const sid = "style-daily"
	for i := 1; i <= 3; i++ {
		text := fmt.Sprintf("好耶，今天第%d件事也搞定了", i)
		if err := AnalyzeInteractionStyle(context.Background(), o, uid, sid, fmt.Sprint(i), text, nil); err != nil {
			t.Fatal(err)
		}
		got := AutomaticMemoryContext(uid, sid, "聊聊天")
		if strings.Contains(got, "轻松口语") != (i == 3) {
			t.Fatalf("wrong promotion boundary %d: %s", i, got)
		}
	}
	if err := AnalyzeInteractionStyle(context.Background(), o, uid, sid, "3", "好耶", nil); err != nil {
		t.Fatal(err)
	}
	if p.calls != 3 {
		t.Fatal("replayed turn requested another analysis")
	}
}

func TestNaturalFeedbackAndSceneSynonyms(t *testing.T) {
	const uid = 887702
	const sid = "style-feedback"
	previous := "这件事先慢慢来。" + strings.Repeat("接下来我们看一看。", 120)
	o, _ := setupStyleAnalysis(t, func(_ context.Context, req openai.ChatCompletionRequest) (string, error) {
		var input struct {
			Current  string `json:"current_user"`
			Previous string `json:"previous_reply"`
		}
		_ = json.Unmarshal([]byte(req.Messages[1].Content), &input)
		switch input.Current {
		case "你刚刚那样先安抚再讲重点，我听着很舒服，保持这个感觉":
			return signalJSON(memory.StyleSignal{Kind: "positive", Key: "comfort-first", Dimension: "tone", Rule: "先简短安抚，再讲重点", Example: "这件事先慢慢来。", Source: input.Current, Confidence: .96}), nil
		case "聊上班的事情，你可以干脆利落一些":
			return signalJSON(memory.StyleSignal{Kind: "teaching", Key: "work-direct", Dimension: "scene:工作", Rule: "工作话题直接表达", Cues: []string{"工作", "上班", "职场"}, Source: input.Current, Confidence: .96}), nil
		default:
			items, _, _ := memory.GetStyleManager().AnalysisSnapshot(config.GetConfig().Character, uid, sid, "peek")
			var ids []string
			for _, item := range items {
				if item.Key == "comfort-first" {
					ids = append(ids, item.ID)
				}
			}
			return signalJSON(memory.StyleSignal{Kind: "negative", Key: "avoid-preamble", Dimension: "tone", Rule: "不再先安抚，直接回应问题", Source: input.Current, Confidence: .98, TargetIDs: ids}), nil
		}
	})
	for i, text := range []string{"你刚刚那样先安抚再讲重点，我听着很舒服，保持这个感觉", "聊上班的事情，你可以干脆利落一些", "不用每次都安慰我，直接聊就好"} {
		if err := AnalyzeInteractionStyle(context.Background(), o, uid, sid, fmt.Sprint(i), text, []openai.ChatCompletionMessage{{Role: "assistant", Content: previous}}); err != nil {
			t.Fatal(err)
		}
	}
	got := memory.GetStyleManager().Recall(config.GetConfig().Character, uid, sid, "上班", 8)
	if len(got) != 2 {
		t.Fatalf("targeted feedback removed unrelated scene: %+v", got)
	}
	for _, item := range got {
		if item.Key == "comfort-first" {
			t.Fatal("negative feedback not applied")
		}
	}
}

func TestStyleEvidenceValidation(t *testing.T) {
	valid := memory.StyleSignal{Kind: "observation", Key: "brief", Dimension: "length", Rule: "简短交流", Source: "好耶", Confidence: .9}
	for _, test := range []struct {
		name     string
		change   func(*memory.StyleSignal)
		previous string
	}{
		{"invented source", func(s *memory.StyleSignal) { s.Source = "幻觉原文" }, ""},
		{"invented example", func(s *memory.StyleSignal) { s.Example = "幻觉样例" }, ""},
		{"unanswered feedback", func(s *memory.StyleSignal) { s.Kind = "positive" }, ""},
		{"foreign target", func(s *memory.StyleSignal) { s.TargetIDs = []string{"other-user-style"} }, ""},
		{"low confidence", func(s *memory.StyleSignal) { s.Confidence = .4 }, ""},
		{"unscoped scene", func(s *memory.StyleSignal) { s.Dimension = "scene:工作" }, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := valid
			test.change(&s)
			if validateStyleSignal(s, "好耶", test.previous, nil) {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
}

func TestObserverFailureAndCancellationDoNotWrite(t *testing.T) {
	for i, mode := range []string{"invalid-json", "provider-error", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o, _ := setupStyleAnalysis(t, func(_ context.Context, _ openai.ChatCompletionRequest) (string, error) {
				if mode == "provider-error" {
					return "", errors.New("unavailable")
				}
				if mode == "cancelled" {
					cancel()
					return signalJSON(memory.StyleSignal{Kind: "teaching", Key: "bad", Dimension: "tone", Rule: "错误写入", Source: "你好", Confidence: .95}), nil
				}
				return "not json", nil
			})
			uid := int64(887710 + i)
			if err := AnalyzeInteractionStyle(ctx, o, uid, "failure", "turn", "你好", nil); err == nil {
				t.Fatal("expected observer failure")
			}
			items, _, _ := memory.GetStyleManager().AnalysisSnapshot(config.GetConfig().Character, uid, "failure", "another")
			if len(items) != 0 {
				t.Fatal("failed analysis wrote memory")
			}
		})
	}
}

func TestObserverTimeoutReservesReplyBudget(t *testing.T) {
	o, _ := setupStyleAnalysis(t, func(ctx context.Context, _ openai.ChatCompletionRequest) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := AnalyzeInteractionStyle(ctx, o, 887720, "timeout", "turn", "你好", nil); err == nil {
		t.Fatal("expected observation timeout")
	}
	if ctx.Err() != nil {
		t.Fatal("observer exhausted the reply budget")
	}
}
