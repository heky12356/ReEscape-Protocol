package memory

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"project-yume/internal/storage"
	"project-yume/internal/utils"
)

const PersonalitySnapshotName = "memory/personality.json"
const PersonalityFlushTaskName = "personality"

type PersonalityChange struct {
	ID            string    `json:"id"`
	Character     string    `json:"character"`
	Field         string    `json:"field"`
	Value         string    `json:"value"`
	Reason        string    `json:"reason"`
	SourceStyleID string    `json:"sourceStyleId"`
	SourceGroupID int64     `json:"sourceGroupId"`
	Status        string    `json:"status"`
	Version       int       `json:"version"`
	CreatedAt     time.Time `json:"createdAt"`
}
type PersonalityManager struct {
	flushMu sync.Mutex
	mu      sync.RWMutex
	items   []PersonalityChange
	store   storage.SnapshotStore
	dirty   storage.DirtyMarker
}

var personalityManager = &PersonalityManager{}

func GetPersonalityManager() *PersonalityManager { return personalityManager }
func (pm *PersonalityManager) ConfigurePersistence(store storage.SnapshotStore, dirty storage.DirtyMarker) error {
	var items []PersonalityChange
	if store != nil {
		data, err := store.Load(PersonalitySnapshotName)
		if err != nil {
			return err
		}
		if len(data) > 0 {
			if err = json.Unmarshal(data, &items); err != nil {
				return err
			}
		}
	}
	pm.mu.Lock()
	pm.store, pm.dirty, pm.items = store, dirty, items
	pm.mu.Unlock()
	return nil
}
func (pm *PersonalityManager) Flush() error {
	pm.flushMu.Lock()
	defer pm.flushMu.Unlock()
	pm.mu.RLock()
	data, err := json.Marshal(pm.items)
	store := pm.store
	pm.mu.RUnlock()
	if err != nil || store == nil {
		return err
	}
	return store.Save(PersonalitySnapshotName, data)
}
func (pm *PersonalityManager) Propose(character, field, value, reason, styleID string, groupID int64, auto bool) bool {
	switch field {
	case "tone", "style", "habits", "interests", "traits":
	default:
		return false
	}
	if strings.TrimSpace(value) == "" || len([]rune(value)) > 180 || styleID == "" {
		return false
	}
	pm.mu.Lock()
	version := 1
	for _, v := range pm.items {
		if v.Character == character && v.Field == field {
			version = max(version, v.Version+1)
			if v.SourceStyleID == styleID && v.Value == value {
				pm.mu.Unlock()
				return false
			}
		}
	}
	status := "candidate"
	if auto {
		status = "active"
		pm.supersedeLocked(character, field)
	}
	pm.items = append(pm.items, PersonalityChange{utils.NewRequestID("persona"), character, field, value, reason, styleID, groupID, status, version, time.Now()})
	dirty := pm.dirty
	pm.mu.Unlock()
	if dirty != nil {
		dirty.MarkDirty(PersonalityFlushTaskName)
	}
	return true
}
func (pm *PersonalityManager) supersedeLocked(character, field string) {
	for i := range pm.items {
		if pm.items[i].Character == character && pm.items[i].Field == field && pm.items[i].Status == "active" {
			pm.items[i].Status = "superseded"
		}
	}
}
func (pm *PersonalityManager) SetStatus(id, status string) error {
	if status != "active" && status != "rejected" {
		return fmt.Errorf("status must be active or rejected")
	}
	pm.mu.Lock()
	index := -1
	for i, v := range pm.items {
		if v.ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		pm.mu.Unlock()
		return fmt.Errorf("personality change not found")
	}
	if status == "active" {
		v := pm.items[index]
		pm.supersedeLocked(v.Character, v.Field)
	}
	pm.items[index].Status = status
	dirty := pm.dirty
	pm.mu.Unlock()
	if dirty != nil {
		dirty.MarkDirty(PersonalityFlushTaskName)
	}
	return nil
}
func (pm *PersonalityManager) List(character string) []PersonalityChange {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := []PersonalityChange{}
	for _, v := range pm.items {
		if v.Character == character {
			out = append(out, v)
		}
	}
	return out
}
func (pm *PersonalityManager) Prompt(character string) string {
	items := pm.List(character)
	lines := []string{}
	for _, v := range items {
		if v.Status == "active" {
			lines = append(lines, v.Field+": "+v.Value)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "【已采纳的人格调整】\n保持基础身份，以下版本化调整影响当前表达与习惯：\n" + strings.Join(lines, "\n")
}
