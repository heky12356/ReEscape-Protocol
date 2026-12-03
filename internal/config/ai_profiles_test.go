package config

import (
	"os"
	"path/filepath"
	"testing"

	"project-yume/internal/modeladapter"
)

func TestAIProfileSetRoundTripAndActiveSelection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	set := AIProfileSet{Active: " default ", Profiles: map[string]AIProfile{
		" default ": {AIBaseURL: " https://example.test/v1 ", AIModel: " model "},
	}}
	if err := SaveAIProfileSet(path, set); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := LoadAIProfileSet(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	name, profile, err := ActiveAIProfile(loaded)
	if err != nil {
		t.Fatalf("active profile: %v", err)
	}
	if name != "default" || profile.AIBaseURL != "https://example.test/v1" || profile.AIModel != "model" {
		t.Fatalf("unexpected active profile: %q %#v", name, profile)
	}
}

func TestLoadAIProfileSetRejectsMalformedJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAIProfileSet(path); err == nil {
		t.Fatal("malformed profile JSON should fail")
	}
}

func TestUpsertAIProfileRejectsPathLikeName(t *testing.T) {
	set := AIProfileSet{}
	if _, err := UpsertAIProfile(&set, "../secret", AIProfile{}); err == nil {
		t.Fatal("path-like profile name should fail")
	}
}

func TestReloadRuntimeConfigRollsBackWhenAIProfileLoadFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := GetConfig()
	previousHost := cfg.Hostadd
	previousProfile := cfg.AiProfile
	t.Setenv("AI_CONFIG_FILE", path)
	t.Setenv("HOSTADD", "changed-during-failed-reload")

	if err := ReloadRuntimeConfig(); err == nil {
		t.Fatal("ReloadRuntimeConfig should fail for malformed AI profile")
	}
	if cfg.Hostadd != previousHost || cfg.AiProfile != previousProfile {
		t.Fatalf("config changed after failed reload: host=%q profile=%q", cfg.Hostadd, cfg.AiProfile)
	}
}

func TestAIProfilePreservesAndValidatesModelAdapterOverrides(t *testing.T) {
	enabled := true
	profile := AIProfile{AIBaseURL: "https://example.test/v1", AIModel: "gateway-alias", AIModelAdapters: []modeladapter.Rule{{Model: "gateway-*", Adapter: "deepseek", ImageInput: &enabled}}}
	path := filepath.Join(t.TempDir(), "profiles.json")
	if err := SaveAIProfileSet(path, AIProfileSet{Active: "default", Profiles: map[string]AIProfile{"default": profile}}); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadAIProfileSet(path)
	if err != nil {
		t.Fatal(err)
	}
	_, restored, err := ActiveAIProfile(loaded)
	if err != nil || len(restored.AIModelAdapters) != 1 || restored.AIModelAdapters[0].ImageInput == nil || !*restored.AIModelAdapters[0].ImageInput {
		t.Fatalf("model override lost during profile round trip: %+v %v", restored, err)
	}
	restored.AIModelAdapters[0].Adapter = "unknown"
	if err := ValidateAIProfile(restored); err == nil {
		t.Fatal("unsupported model adapter accepted")
	}
	before := cloneConfig(GetConfig())
	after := cloneConfig(before)
	after.AiModelAdapters = profile.AIModelAdapters
	if !containsScope(changedScopes(before, after), ScopeModel) {
		t.Fatal("changing model adapters did not trigger model reload")
	}
	copy := cloneConfig(after)
	*copy.AiModelAdapters[0].ImageInput = false
	if !*after.AiModelAdapters[0].ImageInput {
		t.Fatal("configuration snapshots share mutable adapter overrides")
	}
}
