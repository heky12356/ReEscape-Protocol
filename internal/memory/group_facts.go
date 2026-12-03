package memory

import (
	"sort"
	"strings"
	"time"
)

// FindPublicGroupFacts searches all members, with exact scene isolation.
func (fm *FactManager) FindPublicGroupFacts(session, query string, limit int) []FactMemory {
	out := []FactMemory{}
	if !strings.HasPrefix(session, "group:") || limit <= 0 {
		return out
	}
	fm.mu.RLock()
	defer fm.mu.RUnlock()
	keywords := extractMemoryKeywords(query)
	now := time.Now()
	for _, facts := range fm.facts {
		for _, f := range facts {
			if f == nil || f.SessionID != session || f.Status != FactStatusActive || (f.ExpiresAt != nil && f.ExpiresAt.Before(now)) || scoreFact(f, keywords) == 0 {
				continue
			}
			v := *f
			v.Tags = append([]string(nil), f.Tags...)
			v.ExpiresAt = cloneTimePointer(f.ExpiresAt)
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := scoreFact(&out[i], keywords), scoreFact(&out[j], keywords)
		if a != b {
			return a > b
		}
		return out[i].ID < out[j].ID
	})
	return out[:min(limit, len(out))]
}
