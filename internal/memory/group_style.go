package memory

import (
	"sort"
	"strings"
	"time"
)

func signalEvidence(turnID string, s StyleSignal) StyleEvidence {
	if s.EvidenceTurnID != "" {
		turnID = s.EvidenceTurnID
	}
	return StyleEvidence{TurnID: turnID, Kind: s.Kind, Quote: s.Source, At: time.Now(), MessageID: s.MessageID, AuthorID: s.AuthorID, GroupID: s.GroupID}
}

// Group speech is stored in the same expression manager, under its scene scope.
// Only explicitly shareable group observations can cross to other conversations.
func (sm *StyleManager) RecallGroup(character, session, query string, share bool, limit int) []LearnedStyle {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	out := []LearnedStyle{}
	for _, item := range sm.styles {
		if item.Character != character || item.Status != "active" || !strings.HasPrefix(item.SessionID, "group:") {
			continue
		}
		if item.SessionID != session && (!share || !item.Shareable) {
			continue
		}
		if len(item.Cues) > 0 {
			hit := false
			for _, cue := range item.Cues {
				if cue != "" && strings.Contains(strings.ToLower(query), strings.ToLower(cue)) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		out = append(out, cloneStyle(item))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].SessionID == session) != (out[j].SessionID == session) {
			return out[i].SessionID == session
		}
		return styleRank(out[i]) > styleRank(out[j])
	})
	return out[:min(limit, len(out))]
}

func (sm *StyleManager) AllStyles(character string) []LearnedStyle {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	out := []LearnedStyle{}
	for _, item := range sm.styles {
		if item.Character == character {
			out = append(out, cloneStyle(item))
		}
	}
	return out
}
