package memory_test

import (
	"context"
	"encoding/json"
	"testing"

	"project-yume/internal/agent"
	"project-yume/internal/memory"
	toolmemory "project-yume/internal/tools/memory"
)

func TestFactToolValidatesEvidenceAndKeepsPreferencesConsistent(t *testing.T) {
	const uid = 616161
	turn := agent.NewTurnContext(agent.TurnInput{SessionID: "private:616161", UserID: uid, Message: "我不喜欢咖啡"})
	tool := toolmemory.NewRememberFactTool()
	invalid := json.RawMessage(`{"predicate":"dislikes","object":"咖啡","summary":"用户不喜欢咖啡","source_message":"我讨厌咖啡"}`)
	if _, err := tool.Execute(context.Background(), turn, invalid); err == nil {
		t.Fatal("fabricated source accepted")
	}
	memory.GetProfileManager().ApplyPatch(uid, memory.ProfilePatch{Likes: []string{"咖啡"}, PreferredTone: "温柔"})
	valid := json.RawMessage(`{"predicate":"dislikes","object":"咖啡","summary":"用户不喜欢咖啡","source_message":"我不喜欢咖啡","confidence":2}`)
	if _, err := tool.Execute(context.Background(), turn, valid); err != nil {
		t.Fatal(err)
	}
	profile := memory.GetProfileManager().GetProfile(uid)
	facts := memory.GetFactManager().FindRelevantFacts(uid, "咖啡", 4)
	if len(profile.Likes) != 0 || len(profile.Dislikes) != 1 || len(facts) != 1 || facts[0].Confidence != 1 {
		t.Fatalf("inconsistent preference: %+v %+v", profile, facts)
	}
	update := toolmemory.NewUpdateProfileTool()
	if _, err := update.Execute(context.Background(), turn, json.RawMessage(`{"remove_dislikes":["咖啡"],"clear_tone":true}`)); err != nil {
		t.Fatal(err)
	}
	profile = memory.GetProfileManager().GetProfile(uid)
	if len(profile.Dislikes) != 0 || profile.PreferredTone != "" || len(memory.GetFactManager().FindRelevantFacts(uid, "咖啡", 4)) != 0 {
		t.Fatal("tool removal left stale profile/fact")
	}
}
