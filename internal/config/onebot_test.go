package config

import (
	"strings"
	"testing"
)

func TestParseOneBotWSURL(t *testing.T) {
	for _, value := range []string{"ws://127.0.0.1:3001/", "wss://bot.example/onebot", " ws://[::1]:3001/ "} {
		if _, err := ParseOneBotWSURL(value); err != nil {
			t.Fatalf("valid endpoint rejected: %v", err)
		}
	}
	for _, value := range []string{"", "127.0.0.1:3001", "http://localhost:3001/", "ws:///missing-host", "ws://user:secret@localhost/", "ws://localhost/?access_token=secret", "ws://localhost/#secret", "ws://localhost:bad/secret"} {
		_, err := ParseOneBotWSURL(value)
		if err == nil {
			t.Fatal("invalid endpoint accepted")
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatal("endpoint validation disclosed URL credentials")
		}
	}
}

func TestRuntimeReloadOneBotWSURLValidationAndClearing(t *testing.T) {
	setupRuntimeReloadTest(t)
	previous := GetConfig()
	t.Cleanup(func() { configMu.Lock(); config = previous; configMu.Unlock() })
	clearReloadCallbacks()
	t.Cleanup(clearReloadCallbacks)

	t.Setenv("ONEBOT_WS_URL", "ws://127.0.0.1:3001/")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatalf("reload URL: %v", err)
	}
	current := GetConfig()
	if current.OneBotWSURL != "ws://127.0.0.1:3001/" || !containsScope(current.LastReloadScopes, ScopeBot) {
		t.Fatal("endpoint change was not committed to bot scope")
	}
	t.Setenv("ONEBOT_WS_URL", "ws://localhost/?access_token=secret")
	if err := ReloadRuntimeConfig(); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("invalid URL was not rejected without disclosing credentials")
	}
	if GetConfig() != current || GetConfig().Version != current.Version {
		t.Fatal("invalid URL changed the active configuration")
	}
	t.Setenv("ONEBOT_WS_URL", "   ")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatalf("clear URL: %v", err)
	}
	if GetConfig().OneBotWSURL != "" || !containsScope(GetConfig().LastReloadScopes, ScopeBot) {
		t.Fatal("empty override did not restore legacy endpoint selection")
	}
}
