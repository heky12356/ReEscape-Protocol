package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/memory"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

func TestGroupLearningUsesIndependentHumanSourcesAndScopedRecall(t *testing.T) {
	const gid = 884411
	o, p := setupStyleAnalysis(t, nil)
	cfg := config.GetConfig()
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: gid, Observe: true, Learn: true, UseExpressions: true}}
	cfg.GroupChat.ExcludedUsers = []int64{99}
	p.handle = func(_ context.Context, req openai.ChatCompletionRequest) (string, error) {
		var input struct {
			Messages []storage.GroupEvent `json:"messages"`
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		event := input.Messages[0]
		return fmt.Sprintf(`{"expressions":[{"kind":"observation","key":"celebrate","dimension":"scene:庆祝","rule":"庆祝时用轻快短句","example":"好耶","source":"好耶","source_sequence":%d,"confidence":0.95,"cues":["成功"],"meaning":"轻快庆祝","shareable":false}],"personality":[]}`, event.Sequence), nil
	}
	for i := int64(1); i <= 3; i++ {
		event := storage.GroupEvent{Sequence: i, GroupID: gid, MessageID: 100 + i, UserID: 7, Role: "user", Text: "好耶，今天又成功了"}
		if err := AnalyzeGroupExpressions(context.Background(), o, gid, []storage.GroupEvent{event}); err != nil {
			t.Fatal(err)
		}
	}
	text, ids := GroupMemoryContext(8, "group:884411", "成功了")
	if !strings.Contains(text, "庆祝时用轻快短句") || len(ids) != 1 {
		t.Fatal(text, ids)
	}
	styles := memory.GetStyleManager().AllStyles(cfg.Character)
	if len(styles) != 1 || len(styles[0].Evidence) != 3 || styles[0].Evidence[0].AuthorID != 7 || styles[0].Evidence[0].MessageID != 101 {
		t.Fatalf("missing source provenance: %+v", styles)
	}
	// The same original in another batch cannot become a fourth observation.
	if err := AnalyzeGroupExpressions(context.Background(), o, gid, []storage.GroupEvent{{Sequence: 3, GroupID: gid, UserID: 7, Role: "user", Text: "好耶"}, {Sequence: 4, GroupID: gid, UserID: 99, Role: "user", Text: "excluded"}}); err != nil {
		t.Fatal(err)
	}
	if got := memory.GetStyleManager().AllStyles(cfg.Character); len(got[0].Evidence) != 3 {
		t.Fatal("replayed source was learned twice")
	}
	other, _ := GroupMemoryContext(7, "group:111", "成功")
	if strings.Contains(other, "庆祝时用轻快短句") {
		t.Fatal("unshared expression escaped group scope")
	}
}

func TestGroupLearningSkipsMentionOnlyBatches(t *testing.T) {
	o, p := setupStyleAnalysis(t, func(context.Context, openai.ChatCompletionRequest) (string, error) {
		t.Fatal("mention-only batch reached the learning model")
		return "", nil
	})
	cfg := config.GetConfig()
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: 884412, Observe: true, Learn: true}}
	event := storage.GroupEvent{Sequence: 61, GroupID: 884412, MessageID: 144, UserID: 7, Role: "user", Text: "@小白"}
	if err := AnalyzeGroupExpressions(context.Background(), o, 884412, []storage.GroupEvent{event}); err != nil {
		t.Fatal(err)
	}
	if p.calls != 0 {
		t.Fatalf("expected zero learning calls, got %d", p.calls)
	}
}

func TestGroupLearningMarksLowConfidenceBatchProcessed(t *testing.T) {
	const gid = 884413
	o, p := setupStyleAnalysis(t, func(context.Context, openai.ChatCompletionRequest) (string, error) {
		return `{"expressions":[{"kind":"observation","key":"ping","dimension":"scene:群聊","rule":"简短确认在线","example":"在不在","source":"在不在","source_sequence":73,"confidence":0.4,"cues":["在吗"],"avoid":"正式沟通","target_ids":[]}],"personality":[]}`, nil
	})
	cfg := config.GetConfig()
	cfg.GroupChat = config.DefaultGroupChatConfig()
	cfg.GroupChat.Groups = []config.GroupPolicy{{ID: gid, Observe: true, Learn: true}}
	event := storage.GroupEvent{Sequence: 73, GroupID: gid, MessageID: 156, UserID: 7, Role: "user", Text: "在不在"}
	for range 2 {
		if err := AnalyzeGroupExpressions(context.Background(), o, gid, []storage.GroupEvent{event}); err != nil {
			t.Fatal(err)
		}
	}
	if p.calls != 1 {
		t.Fatalf("processed low-confidence batch %d times", p.calls)
	}
}

func TestGroupLearningInputFitsSmallWindowsWithoutChangingStoredSources(t *testing.T) {
	cfg := *config.GetConfig()
	cfg.GroupChat = config.DefaultGroupChatConfig()
	known := make([]memory.LearnedStyle, 30)
	for i := range known {
		known[i] = memory.LearnedStyle{Rule: strings.Repeat("规则", 500), Example: strings.Repeat("样例", 500), Meaning: strings.Repeat("含义", 500), Avoid: []string{strings.Repeat("禁忌", 500)}}
	}
	for _, window := range []int{4096, 8192, 32768} {
		cfg.ContextWindowTokens = window
		events := make([]storage.GroupEvent, window/1024)
		for i := range events {
			events[i] = storage.GroupEvent{Sequence: int64(i + 1), UserID: 7, Role: "user", Text: strings.Repeat("群聊长消息", 2000)}
		}
		req, err := groupLearningRequest(events, known, &cfg)
		if err != nil {
			t.Fatal(window, err)
		}
		if llm.EstimateRequestTokens(req.Messages, req.Tools)+req.MaxTokens > window {
			t.Fatal("request still exceeds window", window)
		}
		if len([]rune(events[0].Text)) != 10000 {
			t.Fatal("durable source was truncated")
		}
	}
}

func TestGroupMemoryDoesNotImportPrivateFactsAndKeepsMemberAttribution(t *testing.T) {
	const uid = 772211
	fm := memory.GetFactManager()
	fm.UpsertFacts(uid, "private:772211", []memory.FactMemory{{Predicate: "likes", Object: "私密咖啡", Summary: "私密咖啡偏好"}})
	fm.UpsertFacts(uid, "group:772211", []memory.FactMemory{{Predicate: "likes", Object: "公开咖啡", Summary: "公开咖啡偏好"}})
	fm.UpsertFacts(uid+1, "group:772211", []memory.FactMemory{{Predicate: "likes", Object: "公开茶叶", Summary: "公开茶叶偏好"}})
	text, _ := GroupMemoryContext(uid, "group:772211", "咖啡 茶叶")
	if strings.Contains(text, "私密咖啡") || !strings.Contains(text, "公开咖啡") || !strings.Contains(text, "公开茶叶") || !strings.Contains(text, "772212") {
		t.Fatal(text)
	}
}
