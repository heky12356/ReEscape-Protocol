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

func TestOneBotImageEndpoint(t *testing.T) {
	for _, test := range []struct {
		cfg  Config
		want string
	}{
		{Config{OneBotImageBaseURL: "https://images.example/prefix", OneBotWSURL: "ws://ignored:3001/ws"}, "https://images.example/prefix"},
		{Config{OneBotWSURL: "ws://server.example:3001/ws"}, "http://server.example:3001"},
		{Config{OneBotWSURL: "wss://server.example:8443/onebot/ws"}, "https://server.example:8443"},
		{Config{OneBotWSURL: "wss://server.example/ws"}, "https://server.example"},
		{Config{Hostadd: "127.0.0.1", WsPort: "3001"}, "http://127.0.0.1:3001"},
		{Config{Hostadd: "::1", WsPort: "3001"}, "http://[::1]:3001"},
		{Config{Hostadd: "[::1]", WsPort: "3001"}, "http://[::1]:3001"},
		{Config{}, ""},
	} {
		if got := test.cfg.OneBotImageEndpoint(); got != test.want {
			t.Errorf("got %q, want %q", got, test.want)
		}
	}
}

func TestRuntimeReloadOneBotImageSettings(t *testing.T) {
	setupRuntimeReloadTest(t)
	previous := GetConfig()
	t.Cleanup(func() { configMu.Lock(); config = previous; configMu.Unlock() })
	clearReloadCallbacks()
	t.Cleanup(clearReloadCallbacks)
	t.Setenv("ONEBOT_WS_URL", "wss://bot.example:8443/ws")
	t.Setenv("ONEBOT_IMAGE_BASE_URL", "https://images.example/files")
	t.Setenv("ONEBOT_IMAGE_ATTEMPT_TIMEOUT_MS", "2000")
	t.Setenv("ONEBOT_IMAGE_TOTAL_TIMEOUT_MS", "6000")
	t.Setenv("ONEBOT_IMAGE_FAILURE_COOLDOWN_MS", "30000")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatal(err)
	}
	current := GetConfig()
	if current.OneBotImageEndpoint() != "https://images.example/files" || current.OneBotImageAttemptTimeoutMs != 2000 || current.OneBotImageTotalTimeoutMs != 6000 || current.OneBotImageFailureCooldownMs != 30000 || !containsScope(current.LastReloadScopes, ScopeRuntime) {
		t.Fatal("image settings were not applied")
	}
	for _, invalid := range []string{"ws://localhost:3001", "https://user:secret@example.com", "http://example.com?token=secret", "http://example.com:bad"} {
		t.Setenv("ONEBOT_IMAGE_BASE_URL", invalid)
		if err := ReloadRuntimeConfig(); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid image URL accepted or credentials leaked", err)
		}
		if GetConfig() != current {
			t.Fatal("failed reload changed active settings")
		}
	}
	t.Setenv("ONEBOT_IMAGE_BASE_URL", "")
	t.Setenv("ONEBOT_IMAGE_TOTAL_TIMEOUT_MS", "0")
	if err := ReloadRuntimeConfig(); err == nil {
		t.Fatal("nonpositive timeout accepted")
	}
	t.Setenv("ONEBOT_IMAGE_TOTAL_TIMEOUT_MS", "6000")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatal(err)
	}
	if GetConfig().OneBotImageEndpoint() != "https://bot.example:8443" {
		t.Fatal("clearing explicit image endpoint did not restore WS fallback")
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

func TestRuntimeReloadOneBotOfflineNotifyUserID(t *testing.T) {
	setupRuntimeReloadTest(t)
	previous := GetConfig()
	t.Cleanup(func() { configMu.Lock(); config = previous; configMu.Unlock() })
	clearReloadCallbacks()
	t.Cleanup(clearReloadCallbacks)

	t.Setenv("ONEBOT_OFFLINE_NOTIFY_USER_ID", "123456")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatal(err)
	}
	current := GetConfig()
	if current.OneBotOfflineNotifyUserID != 123456 || !containsScope(current.LastReloadScopes, ScopeBot) {
		t.Fatal("offline notification recipient was not reloaded")
	}

	t.Setenv("ONEBOT_OFFLINE_NOTIFY_USER_ID", "-1")
	if err := ReloadRuntimeConfig(); err == nil {
		t.Fatal("negative offline notification recipient was accepted")
	}
	if GetConfig() != current {
		t.Fatal("failed recipient reload changed the active configuration")
	}

	t.Setenv("ONEBOT_OFFLINE_NOTIFY_USER_ID", "")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatal(err)
	}
	if GetConfig().OneBotOfflineNotifyUserID != 0 {
		t.Fatal("empty recipient did not disable offline notifications")
	}
}

func TestRuntimeReloadOneBotForwardSettings(t *testing.T) {
	setupRuntimeReloadTest(t)
	previous := GetConfig()
	t.Cleanup(func() { configMu.Lock(); config = previous; configMu.Unlock() })
	clearReloadCallbacks()
	t.Cleanup(clearReloadCallbacks)

	t.Setenv("ONEBOT_FORWARD_ID_FIELD", "message_id")
	t.Setenv("ONEBOT_FORWARD_MAX_DEPTH", "4")
	t.Setenv("ONEBOT_FORWARD_MAX_NODES", "80")
	t.Setenv("ONEBOT_FORWARD_MAX_TEXT_CHARS", "6000")
	t.Setenv("ONEBOT_FORWARD_CONCURRENCY", "6")
	t.Setenv("ONEBOT_FORWARD_TIMEOUT_MS", "12000")
	if err := ReloadRuntimeConfig(); err != nil {
		t.Fatal(err)
	}
	current := GetConfig()
	if current.OneBotForwardIDField != "message_id" ||
		current.OneBotForwardMaxDepth != 4 ||
		current.OneBotForwardMaxNodes != 80 ||
		current.OneBotForwardMaxTextChars != 6000 ||
		current.OneBotForwardConcurrency != 6 ||
		current.OneBotForwardTimeoutMs != 12000 ||
		!containsScope(current.LastReloadScopes, ScopeBot) {
		t.Fatalf("forward settings were not applied: %+v", current)
	}

	t.Setenv("ONEBOT_FORWARD_ID_FIELD", "both")
	if err := ReloadRuntimeConfig(); err == nil {
		t.Fatal("invalid forward id field was accepted")
	}
	if GetConfig() != current {
		t.Fatal("failed forward id reload changed the active configuration")
	}

	t.Setenv("ONEBOT_FORWARD_ID_FIELD", "auto")
	t.Setenv("ONEBOT_FORWARD_CONCURRENCY", "0")
	if err := ReloadRuntimeConfig(); err == nil {
		t.Fatal("nonpositive forward concurrency was accepted")
	}
	if GetConfig() != current {
		t.Fatal("failed forward concurrency reload changed the active configuration")
	}
}
