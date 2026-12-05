package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"

	"project-yume/internal/utils"
)

// Evidence is attached to an actual user turn, never a rolling summary or draft.
type StyleEvidence struct {
	MessageID int64     `json:"message_id,omitempty"`
	AuthorID  int64     `json:"author_id,omitempty"`
	GroupID   int64     `json:"group_id,omitempty"`
	TurnID    string    `json:"turn_id"`
	Kind      string    `json:"kind"`
	Quote     string    `json:"quote"`
	At        time.Time `json:"at"`
}

type StyleUsage struct {
	ReplyHash string   `json:"reply_hash"`
	IDs       []string `json:"ids"`
}

type StyleProgress struct {
	Revision uint64       `json:"revision"`
	Turns    []string     `json:"turns,omitempty"`
	Usage    []StyleUsage `json:"usage,omitempty"`
}

type StyleRevision struct{ Scope, Epoch uint64 }

// StyleSignal is validated against the real input by the service before commit.
type StyleSignal struct {
	Scene           string   `json:"scene,omitempty"`
	Intent          string   `json:"intent,omitempty"`
	EvidenceTurnID  string   `json:"-"`
	MessageID       int64    `json:"message_id,omitempty"`
	AuthorID        int64    `json:"author_id,omitempty"`
	GroupID         int64    `json:"group_id,omitempty"`
	Meaning         string   `json:"meaning,omitempty"`
	Avoid           []string `json:"avoid,omitempty"`
	NegativeExample string   `json:"negative_example,omitempty"`
	Shareable       bool     `json:"shareable,omitempty"`
	Kind            string   `json:"kind"`
	Key             string   `json:"key"`
	Dimension       string   `json:"dimension"`
	Rule            string   `json:"rule"`
	Example         string   `json:"example,omitempty"`
	Cues            []string `json:"cues,omitempty"`
	Source          string   `json:"source"`
	Confidence      float64  `json:"confidence"`
	TargetIDs       []string `json:"target_ids,omitempty"`
}

// UnmarshalJSON accepts the provider's occasional string form for avoid while
// preserving the normalized []string representation used by validation.
func (s *StyleSignal) UnmarshalJSON(data []byte) error {
	type alias StyleSignal
	aux := struct {
		*alias
		Avoid json.RawMessage `json:"avoid"`
	}{alias: (*alias)(s)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(aux.Avoid) == 0 || string(aux.Avoid) == "null" {
		return nil
	}
	var values []string
	if err := json.Unmarshal(aux.Avoid, &values); err == nil {
		s.Avoid = values
		return nil
	}
	var value string
	if err := json.Unmarshal(aux.Avoid, &value); err != nil {
		return err
	}
	if strings.TrimSpace(value) != "" {
		s.Avoid = []string{value}
	} else {
		s.Avoid = nil
	}
	return nil
}

func styleScope(item LearnedStyle) string {
	data, _ := json.Marshal([]any{item.Character, item.UserID, item.SessionID})
	return string(data)
}

func (sm *StyleManager) bumpLocked(scope LearnedStyle) {
	if sm.progress == nil {
		sm.progress = make(map[string]StyleProgress)
	}
	key := styleScope(scope)
	p := sm.progress[key]
	p.Revision++
	sm.progress[key] = p
}

func cloneStyle(item LearnedStyle) LearnedStyle {
	item.Avoid = append([]string(nil), item.Avoid...)
	item.Cues = append([]string(nil), item.Cues...)
	item.Evidence = append([]StyleEvidence(nil), item.Evidence...)
	return item
}

func styleExcerpt(text string, limit int) string {
	r := []rune(text)
	return string(r[:min(limit, len(r))])
}

func replyHash(reply string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(reply)))
	return hex.EncodeToString(h[:])
}

func (sm *StyleManager) matchesReplyLocked(item LearnedStyle, reply string) bool {
	p := sm.progress[styleScope(item)]
	for i := len(p.Usage) - 1; i >= 0; i-- {
		if p.Usage[i].ReplyHash == replyHash(reply) {
			// Generic feedback cannot identify one of several applicable rules.
			return (len(p.Usage[i].IDs) == 1 && containsStyleID(p.Usage[i].IDs, item.ID)) || (item.Example != "" && item.Example == styleExcerpt(reply, 600))
		}
	}
	return item.Example != "" && item.Example == styleExcerpt(reply, 600)
}

func containsStyleID(ids []string, id string) bool {
	for _, value := range ids {
		if value == id {
			return true
		}
	}
	return false
}

// RecordUsage records only rules injected for a reply that was actually delivered.
func (sm *StyleManager) RecordUsage(character string, userID int64, sessionID, reply string, ids []string) {
	if strings.TrimSpace(reply) == "" {
		return
	}
	scope := LearnedStyle{Character: character, UserID: userID, SessionID: sessionID}
	sm.mu.Lock()
	if sm.progress == nil {
		sm.progress = make(map[string]StyleProgress)
	}
	p := sm.progress[styleScope(scope)]
	p.Usage = append(p.Usage, StyleUsage{replyHash(reply), append([]string(nil), ids...)})
	if len(p.Usage) > 32 {
		p.Usage = p.Usage[len(p.Usage)-32:]
	}
	sm.progress[styleScope(scope)] = p
	dirty := sm.dirty
	sm.mu.Unlock()
	if dirty != nil {
		dirty.MarkDirty(StyleFlushTaskName)
	}
}

// AnalysisSnapshot includes pending/rejected habits so the analyzer can reuse
// stable keys, resolve paraphrases and respect explicit corrections.
func (sm *StyleManager) AnalysisSnapshot(character string, userID int64, sessionID, turnID string) ([]LearnedStyle, StyleRevision, bool) {
	scope := LearnedStyle{Character: character, UserID: userID, SessionID: sessionID}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	p := sm.progress[styleScope(scope)]
	revision := StyleRevision{p.Revision, sm.epoch}
	if containsStyleID(p.Turns, turnID) {
		return nil, revision, false
	}
	items := make([]LearnedStyle, 0)
	for _, item := range sm.styles {
		if sameStyleScope(item, scope) && item.Status != "superseded" {
			items = append(items, cloneStyle(item))
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return styleUpdated(items[i]).After(styleUpdated(items[j])) })
	return items[:min(32, len(items))], revision, true
}

func styleUpdated(item LearnedStyle) time.Time {
	if !item.UpdatedAt.IsZero() {
		return item.UpdatedAt
	}
	return item.CreatedAt
}

// Explicit rules outrank observations; repeated independent evidence strengthens
// habits. Unreinforced observations gradually lose priority, not their history.
func styleRank(item LearnedStyle) float64 {
	age := math.Max(0, time.Since(styleUpdated(item)).Hours()/24)
	base := 10.0
	if item.SourceKind != "observation" {
		base = 100
	}
	return base + float64(min(len(item.Evidence), 12))*2 + item.Confidence*3 - math.Min(age/30, 8)
}

// ApplySignals commits one independently observed turn once. Revision checking
// discards results that arrive after teaching, a correction, forget or reload.
func (sm *StyleManager) ApplySignals(character string, userID int64, sessionID, turnID string, revision StyleRevision, signals []StyleSignal, minObservations int) bool {
	if character == "" || userID == 0 || sessionID == "" || turnID == "" {
		return false
	}
	scope := LearnedStyle{Character: character, UserID: userID, SessionID: sessionID}
	sm.mu.Lock()
	if sm.progress == nil {
		sm.progress = make(map[string]StyleProgress)
	}
	key := styleScope(scope)
	p := sm.progress[key]
	if p.Revision != revision.Scope || sm.epoch != revision.Epoch || containsStyleID(p.Turns, turnID) {
		sm.mu.Unlock()
		return false
	}
	minObservations = max(2, minObservations)
	for _, signal := range signals[:min(4, len(signals))] {
		if signal.Kind == "withdraw" {
			for i := range sm.styles {
				item := &sm.styles[i]
				if sameStyleScope(*item, scope) && (item.Status == "active" || item.Status == "candidate") {
					item.Status = "rejected"
					item.RejectedBy = signal.Source
					item.UpdatedAt = time.Now()
				}
			}
			break
		}
		if signal.Kind == "negative" {
			for i := range sm.styles {
				item := &sm.styles[i]
				if sameStyleScope(*item, scope) && containsStyleID(signal.TargetIDs, item.ID) && (item.Status == "active" || item.Status == "candidate") {
					item.Status, item.RejectedBy, item.UpdatedAt = "rejected", signal.Source, time.Now()
					item.Evidence = appendEvidence(item.Evidence, signalEvidence(turnID, signal))
				}
			}
			// A negative can also teach a scoped avoidance rule, including when
			// the unwanted expression was never learned in the first place.
			if signal.Rule == "" {
				continue
			}
		}
		if signal.Key == "" || signal.Rule == "" || signal.Source == "" || len([]rune(signal.Rule)) > 300 {
			continue
		}
		var existing *LearnedStyle
		version := 1
		for i := range sm.styles {
			item := &sm.styles[i]
			if !sameStyleScope(*item, scope) {
				continue
			}
			if item.Key == signal.Key || (item.Key == "" && (item.ID == signal.Key || (item.Dimension == signal.Dimension && item.Rule == signal.Rule))) {
				version = max(version, item.Version+1)
				if existing == nil || item.Version >= existing.Version {
					existing = item
				}
			}
		}
		if signal.Kind == "observation" && existing != nil && (existing.Status == "rejected" || existing.Status == "superseded") {
			continue
		}
		if existing != nil && (existing.Status == "active" || existing.Status == "candidate") && signal.Kind != "negative" {
			if signal.Kind == "observation" {
				// Ordinary chatter cannot rewrite an explicit user requirement.
				if existing.SourceKind != "observation" {
					continue
				}
				existing.Evidence = appendEvidence(existing.Evidence, signalEvidence(turnID, signal))
				if existing.Scene == "" {
					existing.Scene = signal.Scene
				}
				if existing.Intent == "" {
					existing.Intent = signal.Intent
				}
				existing.Confidence = (existing.Confidence + signal.Confidence) / 2
				existing.UpdatedAt = time.Now()
				if len(existing.Evidence) >= minObservations {
					existing.Status = "active"
				}
				continue
			}
			// A new explicit rule gets its own version. Endorsements of the same
			// rule add evidence instead of replacing unrelated examples.
			if signal.Kind == "positive" && existing.Rule == signal.Rule {
				existing.Evidence = appendEvidence(existing.Evidence, signalEvidence(turnID, signal))
				existing.Status, existing.SourceKind, existing.UpdatedAt = "active", "positive_feedback", time.Now()
				continue
			}
			existing.Status = "superseded"
		}
		// Targeted teaching can supersede a semantically conflicting old rule.
		if signal.Kind == "teaching" || signal.Kind == "negative" || signal.Kind == "positive" {
			for i := range sm.styles {
				old := &sm.styles[i]
				if sameStyleScope(*old, scope) && containsStyleID(signal.TargetIDs, old.ID) && (old.Status == "active" || old.Status == "candidate") {
					old.Status = "superseded"
				}
			}
		}
		item := scope
		item.ID, item.Version, item.Status = utils.NewRequestID("style"), version, "active"
		item.Key, item.Dimension, item.Rule = signal.Key, signal.Dimension, signal.Rule
		item.Scene, item.Intent = signal.Scene, signal.Intent
		item.Example, item.Source, item.Confidence = styleExcerpt(signal.Example, 600), signal.Source, signal.Confidence
		item.Cues = append([]string(nil), signal.Cues...)
		item.CreatedAt, item.UpdatedAt = time.Now(), time.Now()
		item.SourceKind = "explicit_teaching"
		if signal.Kind == "observation" {
			item.SourceKind, item.Status = "observation", "candidate"
		}
		if signal.Kind == "positive" {
			item.SourceKind = "positive_feedback"
		}
		item.Meaning, item.NegativeExample, item.Shareable = signal.Meaning, signal.NegativeExample, signal.Shareable
		item.Avoid = append([]string(nil), signal.Avoid...)
		item.Evidence = []StyleEvidence{signalEvidence(turnID, signal)}
		sm.styles = append(sm.styles, item)
	}
	p.Turns = append(p.Turns, turnID)
	if len(p.Turns) > 128 {
		p.Turns = p.Turns[len(p.Turns)-128:]
	}
	p.Revision++
	sm.progress[key] = p
	dirty := sm.dirty
	sm.mu.Unlock()
	if dirty != nil {
		dirty.MarkDirty(StyleFlushTaskName)
	}
	return true
}

func appendEvidence(items []StyleEvidence, item StyleEvidence) []StyleEvidence {
	for _, old := range items {
		if old.TurnID == item.TurnID {
			return items
		}
	}
	items = append(items, item)
	if len(items) > 16 {
		items = items[len(items)-16:]
	}
	return items
}
