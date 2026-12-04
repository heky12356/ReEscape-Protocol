package config

import (
	"encoding/json"
	"testing"
)

func TestAIProfileConcurrencyMissingDefaultAndExplicitZero(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{{`{}`, 10}, {`{"aiMaxConcurrency":0}`, 0}, {`{"aiMaxConcurrency":12345}`, 12345}} {
		var p AIProfile
		if err := json.Unmarshal([]byte(tc.raw), &p); err != nil {
			t.Fatal(err)
		}
		if p.AIMaxConcurrency != tc.want {
			t.Fatalf("%s: %d", tc.raw, p.AIMaxConcurrency)
		}
		p = normalizeAIProfile(p)
		if p.AIMaxConcurrency != tc.want {
			t.Fatal("normalization changed explicit concurrency", p.AIMaxConcurrency)
		}
		p.AIBaseURL = "https://example.test"
		p.AIModel = "test"
		if err := ValidateAIProfile(p); err != nil {
			t.Fatal(err)
		}
		p.AIMaxConcurrency = -1
		if err := ValidateAIProfile(p); err == nil {
			t.Fatal("negative concurrency accepted")
		}
	}
}

func TestGroupReplyConcurrencyDefaultsAndZero(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{{"", 10}, {"0", 0}, {"12345", 12345}, {"-1", -1}} {
		if tc.raw == "" {
			t.Setenv("GROUP_REPLY_CONCURRENCY", "")
		} else {
			t.Setenv("GROUP_REPLY_CONCURRENCY", tc.raw)
		}
		t.Setenv("GROUP_REPLY_MERGE_WINDOW_MS", "1000")
		t.Setenv("GROUP_CHAT_CONFIG", "")
		var cfg Config
		err := loadGroupChatConfig(&cfg)
		if (err != nil) != (tc.want < 0) {
			t.Fatal(tc, err)
		}
		if tc.want >= 0 && cfg.GroupReplyConcurrency != tc.want {
			t.Fatal(tc, cfg.GroupReplyConcurrency)
		}
	}
}

func TestConcurrencyChangesTriggerReloadScopes(t *testing.T) {
	before := cloneConfig(GetConfig())
	after := cloneConfig(before)
	after.AiBackgroundMaxConcurrency++
	if !containsScope(changedScopes(before, after), ScopeModel) {
		t.Fatal("background limit did not reset scheduler")
	}
	after = cloneConfig(before)
	after.GroupReplyConcurrency++
	if !containsScope(changedScopes(before, after), ScopeRuntime) {
		t.Fatal("group concurrency change was not reported")
	}
}
