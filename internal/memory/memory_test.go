package memory

import (
	"testing"
	"time"

	"project-yume/internal/storage"
)

func TestRecallRequiresRelevanceAndRespectsSession(t *testing.T) {
	fm := &FactManager{facts: map[int64][]*FactMemory{}}
	fact := FactMemory{Predicate: "pet", Object: "布偶猫", Summary: "用户养了一只布偶猫", SourceMessage: "我有一只布偶猫"}
	fm.UpsertFacts(1, "private:1", []FactMemory{fact})
	if got := fm.FindRelevantFacts(1, "量子引力是什么", 4); len(got) != 0 {
		t.Fatalf("unrelated recall: %+v", got)
	}
	if got := fm.FindRelevantFacts(1, "你记得我的布偶猫叫什么吗", 4); len(got) != 1 {
		t.Fatalf("Chinese recall: %+v", got)
	}
	if got := fm.FindRelevantFactsInSession(1, "group:2", "布偶猫", 4); len(got) != 0 {
		t.Fatalf("cross-session recall: %+v", got)
	}
	fm.UpsertFacts(1, "group:2", []FactMemory{fact})
	if got := fm.FindRelevantFactsInSession(1, "group:2", "布偶猫", 4); len(got) != 1 {
		t.Fatalf("same object lost in new scope: %+v", got)
	}
	past := time.Now().Add(-time.Hour)
	fm.UpsertFacts(1, "private:1", []FactMemory{{Predicate: "plan", Object: "旅行", Summary: "旅行计划", ExpiresAt: &past}})
	if got := fm.FindRelevantFacts(1, "旅行计划", 4); len(got) != 0 {
		t.Fatalf("expired recall: %+v", got)
	}
	if got := fm.FindRelevantFacts(1, "", 4); len(got) != 0 {
		t.Fatalf("empty query returned arbitrary facts: %+v", got)
	}
}

func TestPreferenceCorrectionRetractsFactCopies(t *testing.T) {
	const userID = 818181
	pm := GetProfileManager()
	fm := GetFactManager()
	pm.ApplyPatch(userID, ProfilePatch{Likes: []string{"咖啡"}, PreferredTone: "温柔"})
	fm.UpsertFacts(userID, "s", []FactMemory{{Predicate: "likes", Object: "咖啡", Summary: "用户喜欢咖啡"}})
	pm.ApplyPatch(userID, ProfilePatch{Dislikes: []string{"咖啡"}})
	profile := pm.GetProfile(userID)
	if len(profile.Likes) != 0 || len(profile.Dislikes) != 1 {
		t.Fatalf("contradictory profile: %+v", profile)
	}
	if got := fm.FindRelevantFacts(userID, "咖啡", 4); len(got) != 0 {
		t.Fatalf("obsolete preference fact: %+v", got)
	}
	pm.ApplyPatch(userID, ProfilePatch{RemoveDislikes: []string{"咖啡"}, ClearTone: true})
	profile = pm.GetProfile(userID)
	if len(profile.Dislikes) != 0 || profile.PreferredTone != "" {
		t.Fatalf("removal failed: %+v", profile)
	}
}

func TestLearnedStylePersistenceVersionsAndScope(t *testing.T) {
	store := storage.NewFileSnapshotStore(t.TempDir())
	sm := &StyleManager{}
	if err := sm.ConfigurePersistence(store, nil); err != nil {
		t.Fatal(err)
	}
	item := LearnedStyle{Character: "fish", UserID: 1, SessionID: "s", Dimension: "tone", Rule: "轻松一点", Source: "以后语气轻松一点", SourceKind: "explicit_teaching"}
	if !sm.Learn(item) {
		t.Fatal("teaching rejected")
	}
	first := sm.Recall("fish", 1, "s", "", 3)[0]
	item.Rule = "沉稳一点"
	item.Source = "以后语气沉稳一点"
	sm.Learn(item)
	if !sm.Restore(first.ID) {
		t.Fatal("rollback failed")
	}
	if err := sm.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded := &StyleManager{}
	if err := reloaded.ConfigurePersistence(store, nil); err != nil {
		t.Fatal(err)
	}
	got := reloaded.Recall("fish", 1, "s", "", 3)
	if len(got) != 1 || got[0].Rule != first.Rule || got[0].Version != 3 || len(reloaded.styles) != 3 {
		t.Fatalf("versions lost: %+v", reloaded.styles)
	}
	if len(reloaded.Recall("other", 1, "s", "", 3)) != 0 || len(reloaded.Recall("fish", 2, "s", "", 3)) != 0 || len(reloaded.Recall("fish", 1, "other", "", 3)) != 0 {
		t.Fatal("style leaked across scope")
	}
	item.Dimension = "example"
	item.Rule = "参考节奏"
	item.Example = "好呀，我们慢慢来。"
	item.SourceKind = "positive_feedback"
	item.Source = "就用这个语气"
	item.Cues = []string{"安慰"}
	sm.Learn(item)
	if len(sm.Recall("fish", 1, "s", "写代码", 3)) != 1 || len(sm.Recall("fish", 1, "s", "需要安慰", 3)) != 2 {
		t.Fatal("scene filtering failed")
	}
	sm.RejectLastReply("fish", 1, "s", "上一轮实际送达的回复")
	if len(sm.Recall("fish", 1, "s", "安慰", 3)) != 2 {
		t.Fatal("unrelated reply withdrew example")
	}
	sm.RejectLastReply("fish", 1, "s", "好呀，我们慢慢来。")
	if len(sm.Recall("fish", 1, "s", "安慰", 3)) != 1 {
		t.Fatal("negative feedback did not withdraw example")
	}
}

func TestInteractionDoesNotRequireInventedEmotionLabels(t *testing.T) {
	mm := &MemoryManager{memories: map[int64]*EmotionalMemory{}}
	mm.RecordInteraction(1, "你好", "你好呀", "", "")
	if len(mm.memories[1].Interactions) != 1 || len(mm.memories[1].Preferences.EmotionCount) != 0 {
		t.Fatal("unclassified interaction was lost or counted as emotion")
	}
}
