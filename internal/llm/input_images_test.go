package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"project-yume/internal/config"
	"project-yume/internal/llmcontent"
	"project-yume/internal/model"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

func TestOneBotWSImageFallbackAndPlaceholderReachProviderAndAudit(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(404)
			return
		}
		// MIME sniffing needs the PNG signature, not a filename or response header.
		w.Write([]byte("\x89PNG\r\n\x1a\nimage"))
	}))
	defer server.Close()
	cfg.OneBotImageBaseURL = ""
	cfg.OneBotWSURL = strings.Replace(server.URL, "http://", "ws://", 1) + "/onebot/ws"
	cfg.OneBotImageAttemptTimeoutMs, cfg.OneBotImageTotalTimeoutMs, cfg.OneBotImageFailureCooldownMs = 3000, 10000, 300000
	cfg.AiModelAdapters = nil
	persistence, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	SetAuditPersistence(persistence)
	defer SetAuditPersistence(nil)
	provider := &imageCaptureProvider{}
	orchestrator, err := NewOrchestrator([]Provider{provider}, map[Task]string{TaskReply: "deepseek-flash"})
	if err != nil {
		t.Fatal(err)
	}
	for i, path := range []string{"/ok", "/missing"} {
		source := "http://127.0.0.1:3001" + path
		message, _ := llmcontent.UserMessage("看看图片", []model.MessagePart{{Type: "image", URL: source}})
		result, err := orchestrator.Complete(WithRequestScope(context.Background(), "private:image-fallback", "image-turn"), TaskReply, openai.ChatCompletionRequest{Messages: []openai.ChatCompletionMessage{message}})
		if err != nil {
			t.Fatal("image processing prevented model call", err)
		}
		actual := provider.requests[i]
		if i == 0 {
			if len(actual.Messages[0].MultiContent) != 2 || !strings.HasPrefix(actual.Messages[0].MultiContent[1].ImageURL.URL, "data:image/png;base64,") {
				t.Fatal("WS image origin was not used")
			}
		} else if !strings.Contains(actual.Messages[0].Content, "暂时无法读取") {
			t.Fatal("provider did not receive placeholder")
		}
		record, err := persistence.Request(context.Background(), "private:image-fallback", result.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(actual)
		if string(record.Request) != string(encoded) {
			t.Fatal("audit differs from prepared request")
		}
		if message.MultiContent[1].ImageURL.URL != source {
			t.Fatal("stored source was overwritten")
		}
	}
}
