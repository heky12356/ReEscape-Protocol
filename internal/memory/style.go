package memory

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"project-yume/internal/storage"
	"project-yume/internal/utils"
)

const StyleSnapshotName = "memory/learned_styles.json"
const StyleFlushTaskName = "learned_styles"

// LearnedStyle augments the character card without rewriting its identity.
// Examples retain their real user-input or delivered-reply provenance.
type LearnedStyle struct {
	Scene           string          `json:"scene,omitempty"`
	Intent          string          `json:"intent,omitempty"`
	ID              string          `json:"id"`
	Character       string          `json:"character"`
	UserID          int64           `json:"user_id"`
	SessionID       string          `json:"session_id"`
	Dimension       string          `json:"dimension"`
	Rule            string          `json:"rule"`
	Example         string          `json:"example,omitempty"`
	Cues            []string        `json:"cues,omitempty"`
	Source          string          `json:"source"`
	SourceKind      string          `json:"source_kind"`
	Version         int             `json:"version"`
	Status          string          `json:"status"`
	CreatedAt       time.Time       `json:"created_at"`
	RejectedBy      string          `json:"rejected_by,omitempty"`
	Meaning         string          `json:"meaning,omitempty"`
	Avoid           []string        `json:"avoid,omitempty"`
	NegativeExample string          `json:"negative_example,omitempty"`
	Shareable       bool            `json:"shareable,omitempty"`
	Key             string          `json:"key,omitempty"`
	Evidence        []StyleEvidence `json:"evidence,omitempty"`
	Confidence      float64         `json:"confidence,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at,omitempty"`
}

type StyleManager struct {
	flushMu  sync.Mutex
	mu       sync.RWMutex
	styles   []LearnedStyle
	store    storage.SnapshotStore
	dirty    storage.DirtyMarker
	progress map[string]StyleProgress
	epoch    uint64
}

var styleManager = &StyleManager{}

func GetStyleManager() *StyleManager { return styleManager }

func (sm *StyleManager) Learn(item LearnedStyle) bool {
	item.Rule = strings.TrimSpace(item.Rule)
	if item.UserID == 0 || item.Character == "" || item.SessionID == "" || item.Dimension == "" || item.Rule == "" || strings.TrimSpace(item.Source) == "" || (item.SourceKind != "explicit_teaching" && item.SourceKind != "positive_feedback") || len([]rune(item.Rule)) > 300 {
		return false
	}
	item.Example = styleExcerpt(item.Example, 600)
	if item.Key == "" && (item.Dimension == "expression" || item.Dimension == "example") {
		item.Key = item.Dimension + ":" + replyHash(item.Rule + item.Example)[:16]
	}
	sm.mu.Lock()
	version := 1
	for i := range sm.styles {
		old := &sm.styles[i]
		if !sameStyleScope(*old, item) || old.Dimension != item.Dimension {
			continue
		}
		if (item.Dimension == "expression" || item.Dimension == "example") && old.Key != item.Key {
			continue
		}
		version = max(version, old.Version+1)
		if old.Status == "active" || old.Status == "candidate" {
			if old.Rule == item.Rule && old.Example == item.Example {
				if old.Status == "candidate" {
					old.Status, old.SourceKind, old.Source = "active", item.SourceKind, item.Source
				}
				old.UpdatedAt = time.Now()
				sm.bumpLocked(item)
				dirty := sm.dirty
				sm.mu.Unlock()
				if dirty != nil {
					dirty.MarkDirty(StyleFlushTaskName)
				}
				return false
			}
			old.Status = "superseded"
		}
	}
	item.ID, item.Version, item.Status, item.CreatedAt = utils.NewRequestID("style"), version, "active", time.Now()
	item.UpdatedAt = item.CreatedAt
	item.RejectedBy = ""
	item.Cues = append([]string(nil), item.Cues...)
	sm.styles = append(sm.styles, item)
	sm.bumpLocked(item)
	dirty := sm.dirty
	sm.mu.Unlock()
	if dirty != nil {
		dirty.MarkDirty(StyleFlushTaskName)
	}
	return true
}

func sameStyleScope(a, b LearnedStyle) bool {
	return a.Character == b.Character && a.UserID == b.UserID && a.SessionID == b.SessionID
}

// RejectLastReply withdraws exemplars contradicted by explicit negative feedback.
func (sm *StyleManager) RejectLastReply(character string, userID int64, sessionID, reply string, feedback ...string) {
	sm.mu.Lock()
	changed := false
	for i := range sm.styles {
		item := &sm.styles[i]
		if sameStyleScope(*item, LearnedStyle{Character: character, UserID: userID, SessionID: sessionID}) && item.Status == "active" && reply != "" && sm.matchesReplyLocked(*item, reply) {
			item.Status = "rejected"
			if len(feedback) > 0 {
				item.RejectedBy = feedback[0]
			}
			changed = true
		}
	}
	dirty := sm.dirty
	if changed {
		sm.bumpLocked(LearnedStyle{Character: character, UserID: userID, SessionID: sessionID})
	}
	sm.mu.Unlock()
	if changed && dirty != nil {
		dirty.MarkDirty(StyleFlushTaskName)
	}
}

// Withdraw keeps prior evidence and records the user's explicit correction.
func (sm *StyleManager) Withdraw(character string, userID int64, sessionID, reason string) {
	sm.mu.Lock()
	changed := false
	for i := range sm.styles {
		item := &sm.styles[i]
		if (item.Status == "active" || item.Status == "candidate") && sameStyleScope(*item, LearnedStyle{Character: character, UserID: userID, SessionID: sessionID}) {
			item.Status = "rejected"
			item.RejectedBy = reason
			changed = true
		}
	}
	dirty := sm.dirty
	sm.bumpLocked(LearnedStyle{Character: character, UserID: userID, SessionID: sessionID})
	sm.mu.Unlock()
	if changed && dirty != nil {
		dirty.MarkDirty(StyleFlushTaskName)
	}
}

// Restore creates an auditable new version instead of destroying later history.
func (sm *StyleManager) Restore(id string) bool {
	sm.mu.RLock()
	var found LearnedStyle
	for _, item := range sm.styles {
		if item.ID == id {
			found = item
			break
		}
	}
	sm.mu.RUnlock()
	if found.ID == "" {
		return false
	}
	if found.SourceKind == "observation" {
		found.SourceKind = "explicit_teaching"
		found.Source = "恢复历史习惯：" + found.Source
	}
	return sm.Learn(found)
}

func (sm *StyleManager) Recall(character string, userID int64, sessionID, query string, limit int) []LearnedStyle {
	if limit <= 0 {
		return nil
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	result := make([]LearnedStyle, 0)
	for _, item := range sm.styles {
		if item.Status != "active" || !sameStyleScope(item, LearnedStyle{Character: character, UserID: userID, SessionID: sessionID}) {
			continue
		}
		if len(item.Cues) > 0 {
			matched := false
			for _, cue := range item.Cues {
				if cue != "" && strings.Contains(strings.ToLower(query), strings.ToLower(cue)) {
					matched = true
				}
			}
			if !matched {
				continue
			}
		}
		item = cloneStyle(item)
		result = append(result, item)
	}
	sort.SliceStable(result, func(i, j int) bool { return styleRank(result[i]) > styleRank(result[j]) })
	return result[:min(limit, len(result))]
}

func (sm *StyleManager) ConfigurePersistence(store storage.SnapshotStore, dirty storage.DirtyMarker) error {
	var snapshot struct {
		Styles   []LearnedStyle           `json:"styles"`
		Progress map[string]StyleProgress `json:"progress,omitempty"`
	}
	if store != nil {
		data, err := store.Load(StyleSnapshotName)
		if err != nil {
			return fmt.Errorf("load learned styles: %w", err)
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &snapshot); err != nil {
				return fmt.Errorf("decode learned styles: %w", err)
			}
		}
	}
	sm.mu.Lock()
	sm.store, sm.dirty = store, dirty
	sm.epoch++
	if store != nil {
		sm.styles = snapshot.Styles
		sm.progress = snapshot.Progress
	}
	sm.mu.Unlock()
	return nil
}

func (sm *StyleManager) Flush() error {
	sm.flushMu.Lock()
	defer sm.flushMu.Unlock()
	sm.mu.RLock()
	store := sm.store
	data, err := json.MarshalIndent(struct {
		Styles   []LearnedStyle           `json:"styles"`
		Progress map[string]StyleProgress `json:"progress,omitempty"`
	}{sm.styles, sm.progress}, "", "  ")
	sm.mu.RUnlock()
	if err != nil {
		return err
	}
	if store == nil {
		return nil
	}
	return store.Save(StyleSnapshotName, data)
}
