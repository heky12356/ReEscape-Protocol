package service

import (
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
	"project-yume/internal/memory"
	"project-yume/internal/state"
)

func TestAutomaticMemoryIndependentOfEmotionsAndWriteTools(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.EnableLongTermMemory = true
	cfg.EnableStyleLearning = true
	cfg.EnableEmotionalMemory = false
	cfg.ReactAllowWriteTools = false
	cfg.Character = "test-auto"
	const uid = 727272
	const sid = "private:727272"
	IngestUserMemory(uid, sid, "我喜欢咖啡", nil)
	if got := AutomaticMemoryContext(uid, sid, "咖啡怎么样"); !strings.Contains(got, "咖啡") {
		t.Fatalf("automatic recall missing: %s", got)
	}
	IngestUserMemory(uid, sid, "我不喜欢咖啡", nil)
	p := memory.GetProfileManager().GetProfile(uid)
	if len(p.Likes) != 0 || len(p.Dislikes) != 1 {
		t.Fatalf("correction failed: %+v", p)
	}
	IngestUserMemory(uid, sid, "我不再讨厌咖啡", nil)
	if len(memory.GetProfileManager().GetProfile(uid).Dislikes) != 0 || len(memory.GetFactManager().FindRelevantFacts(uid, "咖啡", 4)) != 0 {
		t.Fatal("retraction retained stale copy")
	}
	IngestUserMemory(uid, sid, "以后说话温柔一点", nil)
	ctx := AutomaticMemoryContext(uid, sid, "你好")
	if !strings.Contains(ctx, "温柔") || !strings.Contains(ctx, "习得表达") {
		t.Fatalf("learned style absent: %s", ctx)
	}
}

func TestStyleFeedbackUsesOnlyImmediatelyDeliveredReply(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.EnableStyleLearning = true
	cfg.Character = "test-feedback"
	const uid = 737373
	const sid = "private:737373"
	IngestUserMemory(uid, sid, "就用这个语气", []openai.ChatCompletionMessage{{Role: "assistant", Content: "我们慢慢来，没关系。"}, {Role: "user", Content: "未回答的新问题"}})
	if len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "", 3)) != 0 {
		t.Fatal("feedback attached to stale reply")
	}
	IngestUserMemory(uid, sid, "就用这个语气", []openai.ChatCompletionMessage{{Role: "assistant", Content: "我们慢慢来，没关系。"}})
	got := memory.GetStyleManager().Recall(cfg.Character, uid, sid, "", 3)
	if len(got) != 1 || got[0].Example != "我们慢慢来，没关系。" || got[0].Source != "就用这个语气" {
		t.Fatalf("feedback evidence lost: %+v", got)
	}
	IngestUserMemory(uid, sid, "不要这样说", []openai.ChatCompletionMessage{{Role: "assistant", Content: "另一条实际回复"}})
	if len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "", 3)) != 1 {
		t.Fatal("negative feedback withdrew an unrelated example")
	}
	IngestUserMemory(uid, sid, "不要这样说", []openai.ChatCompletionMessage{{Role: "assistant", Content: "我们慢慢来，没关系。"}})
	if len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "", 3)) != 0 {
		t.Fatal("matching negative feedback ignored")
	}
}

func TestRecallFollowsContinuationWithoutContaminatingNewTopic(t *testing.T) {
	history := []openai.ChatCompletionMessage{{Role: "user", Content: "说说布偶猫"}, {Role: "assistant", Content: "可以"}}
	if got := contextualMemoryQuery("然后呢", history); !strings.Contains(got, "布偶猫") {
		t.Fatal("continuation lost topic")
	}
	if got := contextualMemoryQuery("量子引力", history); strings.Contains(got, "布偶猫") {
		t.Fatal("new topic contaminated by history")
	}
	sm := state.GetManager()
	sm.ClearAllSessions()
	t.Cleanup(sm.ClearAllSessions)
}

func TestStyleTeachingScenesAndForget(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.EnableStyleLearning = true
	cfg.EnableLongTermMemory = true
	cfg.Character = "scene-style"
	const uid = 747474
	const sid = "private:747474"
	IngestUserMemory(uid, sid, "以后在工作时回复直接一点", nil)
	if memory.GetProfileManager().GetProfile(uid).PreferredTone != "" {
		t.Fatal("scene rule became global tone")
	}
	if len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "今天工作", 3)) != 1 || len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "聊聊猫", 3)) != 0 {
		t.Fatal("scene rule escaped applicability")
	}
	IngestUserMemory(uid, sid, "学一下这个说法：「慢慢来呀」", nil)
	got := memory.GetStyleManager().Recall(cfg.Character, uid, sid, "你好", 3)
	if len(got) != 1 || got[0].Example != "慢慢来呀" {
		t.Fatalf("taught example lost: %+v", got)
	}
	IngestUserMemory(uid, sid, "以后说话温柔一点，回复简短一点", nil)
	if len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "工作", 10)) != 4 {
		t.Fatal("multiple taught dimensions not learned")
	}
	IngestUserMemory(uid, sid, "忘掉学到的说话方式", nil)
	if len(memory.GetStyleManager().Recall(cfg.Character, uid, sid, "工作", 10)) != 0 || memory.GetProfileManager().GetProfile(uid).PreferredTone != "" {
		t.Fatal("forget did not withdraw learned style")
	}
	for _, text := range []string{"如果我说说话温柔点，你会怎么样", "请解释简短一点是什么意思", "你是不是希望我说话直接点"} {
		patch, _ := ExtractStructuredMemory(text)
		if !patch.Empty() {
			t.Fatalf("discussion became preference: %q %+v", text, patch)
		}
	}
}
