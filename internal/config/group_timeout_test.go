package config

import (
	"strconv"
	"testing"
)

func TestRuntimeReloadGroupDecisionTimeout(t *testing.T) {
	setupRuntimeReloadTest(t)
	previous := GetConfig()
	t.Cleanup(func() { configMu.Lock(); config = previous; configMu.Unlock() })
	clearReloadCallbacks()
	t.Cleanup(clearReloadCallbacks)
	t.Setenv("GROUP_DECISION_TIMEOUT_MS", "90000")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatal(err)
	}
	current := GetConfig()
	if current.GroupDecisionTimeoutMs != 90000 || !containsScope(current.LastReloadScopes, ScopeRuntime) {
		t.Fatal("group decision timeout reload was not applied to runtime scope")
	}
	for _, value := range []int{0, -1} {
		t.Setenv("GROUP_DECISION_TIMEOUT_MS", strconv.Itoa(value))
		if err := ReloadRuntimeConfig(); err == nil {
			t.Fatal("nonpositive group decision timeout accepted")
		}
		if GetConfig() != current {
			t.Fatal("invalid timeout changed active config")
		}
	}
}
