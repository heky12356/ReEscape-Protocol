package llm

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

func TestRequestAuditPersistsExactBodyAndFailureWithinSession(t *testing.T) {
	p, err := storage.OpenPersistence(storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	SetAuditDatabase(p.Database())
	defer SetAuditDatabase(nil)
	want := errors.New("provider unavailable")
	o, _ := NewOrchestrator([]Provider{&testProvider{name: "fake", err: want}}, map[Task]string{TaskReply: "reply-model"})
	req := openai.ChatCompletionRequest{Messages: []openai.ChatCompletionMessage{{Role: "system", Content: "test personality"}, {Role: "user", Content: "群聊正文"}}, MaxTokens: 123, Temperature: .2}
	result, err := o.Complete(WithRequestScope(context.Background(), "group:42", "turn-1"), TaskReply, req)
	if !errors.Is(err, want) {
		t.Fatal(err)
	}
	record, err := p.Request(context.Background(), "group:42", result.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	var stored openai.ChatCompletionRequest
	if err = json.Unmarshal(record.Request, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Model != "reply-model" || stored.MaxTokens != 123 || stored.Messages[1].Content != "群聊正文" || record.CompletedAt == "" || record.Error != want.Error() {
		t.Fatalf("incomplete audit: %+v %+v", record, stored)
	}
	if _, err = p.Request(context.Background(), "private:42", result.RequestID); err == nil {
		t.Fatal("request read crossed session boundary")
	}
}
