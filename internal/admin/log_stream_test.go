package admin

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSQLiteLogStreamDefaultsEmptyFileAndAppends(t *testing.T) {
	p, engine := setupStateAdmin(t, "sqlite")
	appendLog := func(payload string) {
		t.Helper()
		if _, err := p.ExecWrite(context.Background(), "INSERT INTO runtime_logs(created_at,kind,payload) VALUES(?,?,?)", "now", "application", payload); err != nil {
			t.Fatal(err)
		}
	}
	appendLog("initial entry")
	srv := httptest.NewServer(engine)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/admin/logs/stream?file=&lines=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer query-test-key")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected stream response: %d %v", resp.StatusCode, resp.Header)
	}
	scanner := bufio.NewScanner(resp.Body)
	waitEvent := func(event, content string) {
		t.Helper()
		found := false
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "event:") {
				found = line == "event: "+event
			}
			if found && strings.HasPrefix(line, "data:") && strings.Contains(line, content) {
				return
			}
		}
		t.Fatalf("missing %s event containing %q: %v", event, content, scanner.Err())
	}
	waitEvent("init", "initial entry")
	appendLog("next entry")
	waitEvent("append", "next entry")
}
