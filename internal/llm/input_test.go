package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"project-yume/internal/config"
	"project-yume/internal/llmcontent"
	"project-yume/internal/model"
	"project-yume/internal/modeladapter"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

type imageCaptureProvider struct {
	requests []openai.ChatCompletionRequest
}

func (p *imageCaptureProvider) Name() string { return "image-capture" }
func (p *imageCaptureProvider) Complete(_ context.Context, request openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
	p.requests = append(p.requests, request)
	return openai.ChatCompletionResponse{Model: request.Model}, nil
}

func TestImageAdaptationUsesActualTaskModelAndAuditsThePreparedRequest(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() { *cfg = previous })
	cfg.AiModelAdapters, cfg.EnableVisionInput, cfg.VisionImageDetail = nil, false, "low"
	persistence, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer persistence.Close()
	SetAuditDatabase(persistence.Database())
	defer SetAuditDatabase(nil)
	provider := &imageCaptureProvider{}
	orchestrator, _ := NewOrchestrator([]Provider{provider}, map[Task]string{TaskReply: "deepseek-ai/DeepSeek-V4.1-Flash", TaskMemory: "deepseek-v4-pro"})
	const imageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	imageData, err := base64.StdEncoding.DecodeString(imageBase64)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(imageData) }))
	defer server.Close()
	imageURL := server.URL + "/file/image.png"
	message, _ := llmcontent.UserMessage("看图", []model.MessagePart{{Type: "image", URL: imageURL}})
	request := openai.ChatCompletionRequest{Messages: []openai.ChatCompletionMessage{message}}
	for i, task := range []Task{TaskReply, TaskMemory, TaskMemory} {
		if i == 2 {
			enabled := true
			cfg.AiModelAdapters = []modeladapter.Rule{{Model: "deepseek-v4-pro", ImageInput: &enabled}}
		}
		result, err := orchestrator.Complete(WithRequestScope(context.Background(), "private:image-test", "image-turn"), task, request)
		if err != nil {
			t.Fatal(err)
		}
		actual := provider.requests[i]
		wantImage := i != 1
		if (len(actual.Messages[0].MultiContent) > 0) != wantImage || actual.Model != orchestrator.Model(task) {
			t.Fatalf("wrong model capability for request %d: %+v", i, actual)
		}
		if wantImage && actual.Messages[0].MultiContent[1].ImageURL.URL != "data:image/png;base64,"+imageBase64 {
			t.Fatal("provider did not receive the local image bytes")
		}
		record, err := persistence.Request(context.Background(), "private:image-test", result.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(actual)
		if string(record.Request) != string(encoded) {
			t.Fatalf("audit did not match the actual provider request: %s != %s", record.Request, encoded)
		}
	}
	if len(message.MultiContent) != 2 || message.MultiContent[1].ImageURL.Detail != "" || message.MultiContent[1].ImageURL.URL != imageURL {
		t.Fatal("model switching or adaptation modified the stored canonical image")
	}
}
