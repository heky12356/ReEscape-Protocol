package config

import "testing"

func TestGroupChatReplyLimitAllowsZeroAndHasNoUpperCap(t *testing.T) {
	for _, limit := range []int{0, 121, 100000} {
		cfg := DefaultGroupChatConfig()
		cfg.MaxRepliesPerHour = limit
		if err := ValidateGroupChatConfig(cfg); err != nil {
			t.Fatalf("limit %d should be valid: %v", limit, err)
		}
	}

	cfg := DefaultGroupChatConfig()
	cfg.MaxRepliesPerHour = -1
	if err := ValidateGroupChatConfig(cfg); err == nil {
		t.Fatal("negative reply limit should be rejected")
	}
}
