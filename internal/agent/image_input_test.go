package agent

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"project-yume/internal/config"
	"project-yume/internal/llmcontent"
	"project-yume/internal/model"

	openai "github.com/sashabaranov/go-openai"
)

func TestRuntimeAutomaticallyAttachesImagesWithoutAnotherModelCall(t *testing.T) {
	provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return submittedReplyMessage(`{"segments":[{"text":"看到了图片"}]}`), nil
	}}
	runtime, _ := newFinalReplyTestRuntime(t, provider, 1)
	cfg := config.GetConfig()
	cfg.AiReplyModel, cfg.EnableVisionInput, cfg.AiModelAdapters = "deepseek-ai/DeepSeek-V4.1-Flash", false, nil
	turn := NewTurnContext(TurnInput{SessionID: "private:881122", UserID: 881122, Message: "这是什么？", ChatType: 1,
		Parts: []model.MessagePart{{Type: "image", File: "https://example.test/question.png"}},
	})
	// The same normalized message can already exist in stored history. It should
	// be included once, with the turn envelope and original image reference.
	history, _ := llmcontent.UserMessage(turn.Message(), turn.Parts())
	turn.frozenHistory = []openai.ChatCompletionMessage{history}
	result, err := runtime.RunTurn(context.Background(), turn)
	if err != nil || !result.ShouldSend || len(provider.requests) != 1 {
		t.Fatalf("image handling added a model call or failed: %+v %v", result, err)
	}
	images, userText := 0, ""
	for _, message := range provider.requests[0].Messages {
		for _, part := range message.MultiContent {
			if part.ImageURL != nil {
				images++
				if part.ImageURL.URL != "https://example.test/question.png" {
					t.Fatal("image source changed", part.ImageURL.URL)
				}
			}
			userText += part.Text
		}
	}
	if images != 1 || !strings.Contains(userText, "这是什么？") || !strings.Contains(userText, "Current Turn Context") {
		t.Fatalf("image or current-turn context was lost or duplicated: images=%d text=%s", images, userText)
	}
}

func TestRuntimeInlinesLocalImagesForPrivateAndGroupChat(t *testing.T) {
	const imageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(imageBase64)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }))
	defer server.Close()
	for _, test := range []struct {
		session  string
		chatType int
		groupID  int64
	}{
		{"private:881122", 1, 0},
		{"group:933674904", 0, 933674904},
	} {
		t.Run(test.session, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
				return submittedReplyMessage(`{"segments":[{"text":"看到了图片"}]}`), nil
			}}
			runtime, _ := newFinalReplyTestRuntime(t, provider, 1)
			cfg := config.GetConfig()
			cfg.AiReplyModel, cfg.EnableVisionInput, cfg.AiModelAdapters = "deepseek-ai/DeepSeek-V4.1-Flash", false, nil
			imageURL := server.URL + "/file/question.png"
			turn := NewTurnContext(TurnInput{
				SessionID: test.session, UserID: 881122, GroupID: test.groupID, ChatType: test.chatType,
				Message: "这是什么？", Parts: []model.MessagePart{{Type: "image", URL: imageURL}},
			})
			history, _ := llmcontent.UserMessage(turn.Message(), turn.Parts())
			turn.frozenHistory = []openai.ChatCompletionMessage{history}
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil || !result.ShouldSend || len(provider.requests) != 1 {
				t.Fatalf("local image turn failed or added a model call: %+v %v", result, err)
			}
			images := 0
			for _, message := range provider.requests[0].Messages {
				for _, part := range message.MultiContent {
					if part.ImageURL != nil {
						images++
						if part.ImageURL.URL != "data:image/png;base64,"+imageBase64 {
							t.Fatal("model received a local URL instead of image bytes")
						}
					}
				}
			}
			if images != 1 || history.MultiContent[1].ImageURL.URL != imageURL || turn.Parts()[0].URL != imageURL {
				t.Fatalf("image duplicated or history mutated: images=%d", images)
			}
		})
	}
}
