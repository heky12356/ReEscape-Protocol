package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"project-yume/internal/config"
)

func TestGroupConfigReloadFailureRestoresConfigFileAndEnvironment(t *testing.T) {
	cfg := config.GetConfig()
	old := cfg.EnvFile
	cfg.EnvFile = filepath.Join(t.TempDir(), "config.env")
	defer func() { cfg.EnvFile = old }()
	original := []byte("# original\nGROUP_CHAT_CONFIG=\"\"\n")
	if err := os.WriteFile(cfg.EnvFile, original, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GROUP_CHAT_CONFIG", "")
	p, _ := setupStateAdmin(t, "sqlite")
	engine := (&server{persistence: p, reloadRuntimeConfig: func() error { return errors.New("reload rejected") }}).routes()
	data, _ := json.Marshal(config.DefaultGroupChatConfig())
	req := httptest.NewRequest("PUT", "/api/admin/group-config", strings.NewReader(string(data)))
	req.Header.Set("Authorization", "Bearer query-test-key")
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, req)
	if response.Code != 400 {
		t.Fatal(response.Code, response.Body.String())
	}
	after, err := os.ReadFile(cfg.EnvFile)
	if err != nil || string(after) != string(original) || os.Getenv("GROUP_CHAT_CONFIG") != "" {
		t.Fatal("failed reload left mutated configuration", err)
	}
}

func TestRequestInspectionRequiresAuthAndMatchingSession(t *testing.T) {
	p, engine := setupStateAdmin(t, "sqlite")
	_, err := p.ExecWrite(context.Background(), `INSERT INTO llm_requests(id,session_id,turn_id,task,provider,model,created_at,request_json) VALUES('r1','group:42','t','reply','test','model','now','{"messages":[]}')`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		auth bool
		code int
	}{{"/api/admin/sessions/group:42/requests", false, 401}, {"/api/admin/sessions/group:42/requests", true, 200}, {"/api/admin/sessions/group:42/requests/r1", true, 200}, {"/api/admin/sessions/private:42/requests/r1", true, 404}} {
		response := stateRequest(engine, "GET", tc.path, tc.auth)
		if response.Code != tc.code {
			t.Fatal(tc.path, response.Code, response.Body.String())
		}
	}
}
