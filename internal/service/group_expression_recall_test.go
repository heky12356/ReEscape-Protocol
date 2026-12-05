package service

import (
	"context"
	"encoding/json"
	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/memory"
	"strings"
	"testing"
)

func TestExpressionSelectionCannotInventOrExceedRankedCandidates(t *testing.T) {
	pool := []memory.LearnedStyle{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	ranked, injected := validateExpressionSelection(pool, []string{"invented", "a", "a", "b", "c", "d"}, []string{"invented", "d", "a", "a", "b", "c"})
	if len(ranked) != 3 || len(injected) != 2 || injected[0].ID != "a" || injected[1].ID != "b" {
		t.Fatal(ranked, injected)
	}
}

func TestSemanticRecallRecoversShortMessageWithoutScopeLeaks(t *testing.T) {
	o, p := setupStyleAnalysis(t, nil)
	cfg := config.GetConfig()
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 42, Observe: true, UseExpressions: true}}
	for _, s := range []memory.LearnedStyle{
		{Character: cfg.Character, UserID: -42, SessionID: "group:42", Dimension: "expression", Rule: "困惑时先简短确认", Example: "啊？", Cues: []string{"表达困惑时"}, Source: "啊？", SourceKind: "explicit_teaching"},
		{Character: cfg.Character, UserID: -43, SessionID: "group:43", Dimension: "expression", Rule: "OTHER GROUP SECRET", Source: "private group", SourceKind: "explicit_teaching"},
		{Character: cfg.Character, UserID: 1, SessionID: "private:1", Dimension: "expression", Rule: "PRIVATE SECRET", Source: "private", SourceKind: "explicit_teaching"},
	} {
		if !memory.GetStyleManager().Learn(s) {
			t.Fatal("failed to set up style")
		}
	}
	p.handle = func(_ context.Context, req openai.ChatCompletionRequest) (string, error) {
		if strings.Contains(req.Messages[1].Content, "SECRET") {
			t.Fatal("expression scope leaked")
		}
		var payload struct {
			Expressions []struct {
				ID string `json:"id"`
			} `json:"expressions"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil || len(payload.Expressions) != 1 {
			t.Fatal(payload, err)
		}
		id := payload.Expressions[0].ID
		data, _ := json.Marshal(map[string]any{"ranked_ids": []string{id}, "injected_ids": []string{id}})
		return string(data), nil
	}
	text, ids, ranked, err := SemanticGroupMemoryContext(context.Background(), o, 1, "group:42", "啊？")
	if err != nil || len(ids) != 1 || len(ranked) != 1 || !strings.Contains(text, "困惑时先简短确认") {
		t.Fatal(text, ids, ranked, err)
	}
}
