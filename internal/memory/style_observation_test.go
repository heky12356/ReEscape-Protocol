package memory

import (
	"encoding/json"
	"fmt"
	"project-yume/internal/storage"
	"strings"
	"testing"
)

func TestStyleSignalAcceptsStringAvoid(t *testing.T) {
	var signal StyleSignal
	if err := json.Unmarshal([]byte(`{"kind":"observation","key":"ping","dimension":"scene:群聊","rule":"简短招呼","source":"在不在","avoid":"正式工作沟通","cues":["在吗"],"confidence":0.9}`), &signal); err != nil {
		t.Fatal(err)
	}
	if len(signal.Avoid) != 1 || signal.Avoid[0] != "正式工作沟通" {
		t.Fatalf("unexpected avoid value: %#v", signal.Avoid)
	}
}

func commitStyleTest(t *testing.T, sm *StyleManager, turn string, signals ...StyleSignal) {
	t.Helper()
	_, revision, pending := sm.AnalysisSnapshot("fish", 1, "chat", turn)
	if !pending || !sm.ApplySignals("fish", 1, "chat", turn, revision, signals, 3) {
		t.Fatalf("failed to commit %s", turn)
	}
}

func TestObservationsNeedIndependentTurnsAndSurviveReload(t *testing.T) {
	sm := &StyleManager{}
	store := storage.NewFileSnapshotStore(t.TempDir())
	if err := sm.ConfigurePersistence(store, nil); err != nil {
		t.Fatal(err)
	}
	s := StyleSignal{Kind: "observation", Key: "casual-short", Dimension: "tone", Rule: "轻松口语，用短句表达", Source: "好耶，慢慢搞", Example: "好耶", Confidence: .92}
	commitStyleTest(t, sm, "turn-1", s, s, s)
	if len(sm.Recall("fish", 1, "chat", "", 8)) != 0 || len(sm.styles[0].Evidence) != 1 {
		t.Fatal("one turn became a habit")
	}
	_, revision, pending := sm.AnalysisSnapshot("fish", 1, "chat", "turn-1")
	if pending || sm.ApplySignals("fish", 1, "chat", "turn-1", revision, []StyleSignal{s}, 3) {
		t.Fatal("replay counted")
	}
	commitStyleTest(t, sm, "turn-2", s)
	if err := sm.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded := &StyleManager{}
	if err := reloaded.ConfigurePersistence(store, nil); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Recall("fish", 1, "chat", "", 8)) != 0 {
		t.Fatal("candidate recalled after restart")
	}
	commitStyleTest(t, reloaded, "turn-3", s)
	got := reloaded.Recall("fish", 1, "chat", "", 8)
	if len(got) != 1 || len(got[0].Evidence) != 3 || got[0].SourceKind != "observation" {
		t.Fatalf("promotion lost evidence: %+v", got)
	}
	if len(reloaded.Recall("other", 1, "chat", "", 8)) != 0 || len(reloaded.Recall("fish", 2, "chat", "", 8)) != 0 || len(reloaded.Recall("fish", 1, "other", "", 8)) != 0 {
		t.Fatal("observation scope leaked")
	}
}

func TestFeedbackTargetsOneHabitAndOrdinarySpeechCannotReviveIt(t *testing.T) {
	sm := &StyleManager{}
	first := StyleSignal{Kind: "observation", Key: "soft", Dimension: "tone", Rule: "温和轻松", Source: "好呀", Confidence: .9}
	second := StyleSignal{Kind: "teaching", Key: "brief", Dimension: "length", Rule: "回复简短", Source: "少说两句", Confidence: .95}
	for i := 1; i <= 3; i++ {
		commitStyleTest(t, sm, fmt.Sprint(i), first)
	}
	commitStyleTest(t, sm, "teach", second)
	var id string
	for _, item := range sm.Recall("fish", 1, "chat", "", 8) {
		if item.Key == "soft" {
			id = item.ID
		}
	}
	commitStyleTest(t, sm, "negative", StyleSignal{Kind: "negative", TargetIDs: []string{id}, Source: "别总这样软绵绵地说", Confidence: .97})
	for i := 4; i <= 7; i++ {
		commitStyleTest(t, sm, fmt.Sprint(i), first)
	}
	got := sm.Recall("fish", 1, "chat", "", 8)
	if len(got) != 1 || got[0].Key != "brief" {
		t.Fatalf("rejection was broad or revived: %+v", got)
	}
	first.Kind = "positive"
	first.Source = "还是温柔一点吧"
	commitStyleTest(t, sm, "restore", first)
	if len(sm.Recall("fish", 1, "chat", "", 8)) != 2 {
		t.Fatal("explicit endorsement could not restore")
	}
}

func TestForgetDiscardsLateAnalysisAndIncludesCandidates(t *testing.T) {
	sm := &StyleManager{}
	s := StyleSignal{Kind: "observation", Key: "soft", Dimension: "tone", Rule: "温和", Source: "好呀", Confidence: .9}
	commitStyleTest(t, sm, "first", s)
	_, revision, _ := sm.AnalysisSnapshot("fish", 1, "chat", "late")
	sm.Withdraw("fish", 1, "chat", "忘掉")
	if sm.ApplySignals("fish", 1, "chat", "late", revision, []StyleSignal{s}, 3) {
		t.Fatal("late result survived forget")
	}
	if sm.styles[0].Status != "rejected" {
		t.Fatal("candidate survived forget")
	}
}

func TestExamplesCoexistLongReplyAcceptedAndUsageIsPrecise(t *testing.T) {
	sm := &StyleManager{}
	item := LearnedStyle{Character: "fish", UserID: 1, SessionID: "chat", Dimension: "example", Rule: "参考语气", Source: "就这样说", SourceKind: "positive_feedback", Example: strings.Repeat("好呀", 500)}
	if !sm.Learn(item) {
		t.Fatal("long delivered reply was rejected")
	}
	item.Example = "第二种表达"
	if !sm.Learn(item) {
		t.Fatal("second example not learned")
	}
	got := sm.Recall("fish", 1, "chat", "", 8)
	if len(got) != 2 {
		t.Fatal("different examples replaced each other")
	}
	sm.RecordUsage("fish", 1, "chat", "实际送达", []string{got[0].ID})
	sm.RejectLastReply("fish", 1, "chat", "实际送达", "别这么说")
	left := sm.Recall("fish", 1, "chat", "", 8)
	if len(left) != 1 || left[0].ID == got[0].ID {
		t.Fatal("feedback did not use delivery provenance")
	}
}
