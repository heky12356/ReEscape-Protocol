package service

import (
	"project-yume/internal/config"
	"project-yume/internal/memory"
	"project-yume/internal/storage"
)

// Keep evidence in storage; inject only the expression needed for this request.
func expressionReferences(styles []memory.LearnedStyle) []map[string]any {
	out := make([]map[string]any, 0, len(styles))
	for _, s := range styles {
		out = append(out, map[string]any{"id": s.ID, "key": s.Key, "scene": s.Scene, "intent": s.Intent, "scope": s.SessionID, "status": s.Status, "rule": memoryExcerpt(s.Rule, 180), "example": memoryExcerpt(s.Example, 180), "meaning": memoryExcerpt(s.Meaning, 200), "avoid": boundedMemoryList(s.Avoid), "negative_example": memoryExcerpt(s.NegativeExample, 180), "observations": len(s.Evidence)})
	}
	return out
}

func publicFactReferences(facts []memory.FactMemory) []map[string]any {
	out := make([]map[string]any, 0, len(facts))
	for _, f := range facts {
		out = append(out, map[string]any{"id": f.ID, "user_id": f.UserID, "session_id": f.SessionID, "summary": memoryExcerpt(f.Summary, 250), "source_excerpt": memoryExcerpt(f.SourceMessage, 160)})
	}
	return out
}

func boundedGroupSources(events []storage.GroupEvent, settings config.GroupChatConfig) []storage.GroupEvent {
	// A batch has at most 100 new messages. Bound the complete analyzer input,
	// including references, without truncating the durable originals.
	budget := max(1000, min(7000, config.GetConfig().ContextWindowTokens/5))
	out := make([]storage.GroupEvent, 0, len(events))
	perMessage := max(16, min(600, budget/max(1, len(events))))
	for _, e := range events {
		e.RawEvent = nil
		if e.Role == "user" && settings.Excludes(e.UserID) {
			continue
		}
		e.Parts = nil
		e.Text = memoryExcerpt(e.Text, perMessage)
		e.Nickname = memoryExcerpt(e.Nickname, 50)
		out = append(out, e)
	}
	return out
}
