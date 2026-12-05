package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

type GroupPolicy struct {
	ID             int64 `json:"id"`
	Observe        bool  `json:"observe"`
	Learn          bool  `json:"learn"`
	UseExpressions bool  `json:"useExpressions"`
	Participate    bool  `json:"participate"`
}

type GroupChatConfig struct {
	Groups                      []GroupPolicy `json:"groups"`
	LearningEnabled             bool          `json:"learningEnabled"`
	UseExpressions              bool          `json:"useExpressions"`
	Autonomous                  bool          `json:"autonomous"`
	LearnBatchSize              int           `json:"learnBatchSize"`
	LearnIntervalSeconds        int           `json:"learnIntervalSeconds"`
	DecisionIntervalSeconds     int           `json:"decisionIntervalSeconds"`
	CooldownSeconds             int           `json:"cooldownSeconds"`
	ThreadFollowupWindowSeconds int           `json:"threadFollowupWindowSeconds"`
	MaxRepliesPerHour           int           `json:"maxRepliesPerHour"`
	ExcludedUsers               []int64       `json:"excludedUsers"`
	ShareExpressions            bool          `json:"shareExpressions"`
	PersonalityMode             string        `json:"personalityMode"`
	PersonalityFields           []string      `json:"personalityFields"`
}

func DefaultGroupChatConfig() GroupChatConfig {
	return GroupChatConfig{Groups: []GroupPolicy{}, LearningEnabled: true, UseExpressions: true, LearnBatchSize: 30, LearnIntervalSeconds: 300, DecisionIntervalSeconds: 30, CooldownSeconds: 120, ThreadFollowupWindowSeconds: 120, MaxRepliesPerHour: 6, ExcludedUsers: []int64{}, PersonalityMode: "off", PersonalityFields: []string{"tone", "style", "habits", "interests", "traits"}}
}

func ParseGroupChatConfig(raw string) (GroupChatConfig, error) {
	result := DefaultGroupChatConfig()
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			return result, fmt.Errorf("invalid GROUP_CHAT_CONFIG: %w", err)
		}
	}
	if result.Groups == nil {
		result.Groups = []GroupPolicy{}
	}
	if result.ExcludedUsers == nil {
		result.ExcludedUsers = []int64{}
	}
	if result.PersonalityFields == nil {
		result.PersonalityFields = []string{}
	}
	return result, ValidateGroupChatConfig(result)
}

func ValidateGroupChatConfig(c GroupChatConfig) error {
	if c.LearnBatchSize < 2 || c.LearnBatchSize > 100 || c.LearnIntervalSeconds < 5 || c.LearnIntervalSeconds > 86400 || c.DecisionIntervalSeconds < 2 || c.DecisionIntervalSeconds > 3600 || c.CooldownSeconds < 0 || c.CooldownSeconds > 86400 || c.ThreadFollowupWindowSeconds < 0 || c.ThreadFollowupWindowSeconds > 3600 || c.MaxRepliesPerHour < 0 {
		return fmt.Errorf("group learning/participation limits are invalid")
	}
	if c.PersonalityMode != "off" && c.PersonalityMode != "suggest" && c.PersonalityMode != "auto" {
		return fmt.Errorf("personalityMode must be off, suggest or auto")
	}
	ids := map[int64]bool{}
	for _, g := range c.Groups {
		if g.ID <= 0 || ids[g.ID] {
			return fmt.Errorf("group IDs must be positive and unique")
		}
		ids[g.ID] = true
	}
	for _, id := range c.ExcludedUsers {
		if id <= 0 {
			return fmt.Errorf("excluded user IDs must be positive")
		}
	}
	for _, field := range c.PersonalityFields {
		switch field {
		case "tone", "style", "habits", "interests", "traits":
		default:
			return fmt.Errorf("unsupported personality field %q", field)
		}
	}
	return nil
}

func (c GroupChatConfig) Policy(id int64) (GroupPolicy, bool) {
	for _, g := range c.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return GroupPolicy{}, false
}
func (c GroupChatConfig) Excludes(id int64) bool {
	for _, uid := range c.ExcludedUsers {
		if uid == id {
			return true
		}
	}
	return false
}

func loadGroupChatConfig(cfg *Config) error {
	cfg.GroupReplyConcurrency = getIntEnv("GROUP_REPLY_CONCURRENCY", 10)
	cfg.GroupReplyMergeWindowMs = getIntEnv("GROUP_REPLY_MERGE_WINDOW_MS", 1000)
	if cfg.GroupReplyConcurrency < 0 || cfg.GroupReplyMergeWindowMs < 0 {
		return fmt.Errorf("group reply concurrency and merge window must be >= 0")
	}
	cfg.GroupDecisionTimeoutMs = getIntEnv("GROUP_DECISION_TIMEOUT_MS", 120000)
	value, err := ParseGroupChatConfig(getStringEnv("GROUP_CHAT_CONFIG", ""))
	if err == nil {
		cfg.GroupChat = value
	}
	return err
}
