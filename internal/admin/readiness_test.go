package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/storage"
)

func TestSQLiteReadinessUsesActiveDatabaseAndNeverCreatesLogs(t *testing.T) {
	cfg := config.GetConfig()
	previousData, previousLog := cfg.DataDir, cfg.LogDir
	previousFile, previousRaw, connected := cfg.LogToFile, cfg.EnableAIRawLog, connect.IsConnected()
	defer func() {
		cfg.DataDir, cfg.LogDir = previousData, previousLog
		cfg.LogToFile, cfg.EnableAIRawLog = previousFile, previousRaw
		connect.SetConnected(connected)
	}()
	root := t.TempDir()
	cfg.DataDir, cfg.LogDir = filepath.Join(root, "unused-data"), filepath.Join(root, "logs")
	cfg.LogToFile, cfg.EnableAIRawLog = true, true
	connect.SetConnected(true)
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: filepath.Join(root, "actual-data"), SQLitePath: filepath.Join(root, "custom", "runtime.sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s := &server{persistence: p}
	probe := func() (*httptest.ResponseRecorder, healthResponse) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/readyz", nil)
		s.handleReady(c)
		var response healthResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return w, response
	}
	w, response := probe()
	if w.Code != http.StatusOK || response.Checks["sqlite"] != "ok" {
		t.Fatalf("readiness: %d %+v", w.Code, response)
	}
	if _, exists := response.Checks["log_dir"]; exists {
		t.Fatal("SQLite readiness still requires log directory")
	}
	for _, name := range []string{cfg.LogDir, cfg.DataDir} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("health check created unused directory %s: %v", name, err)
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	w, response = probe()
	if w.Code != http.StatusServiceUnavailable || response.Checks["sqlite"] == "ok" {
		t.Fatalf("closed database reported healthy: %d %+v", w.Code, response)
	}
}
