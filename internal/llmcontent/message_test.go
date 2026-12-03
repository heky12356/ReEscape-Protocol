package llmcontent

import (
	"testing"

	"project-yume/internal/model"
)

func TestUserMessagePreservesTextAndAvailableImageReferences(t *testing.T) {
	for _, attachment := range []model.MessagePart{
		{Type: "image", URL: "https://example.test/a.png"},
		{Type: "image", File: "https://example.test/a.png"},
		{Type: "image", File: "data:image/png;base64,aGVsbG8="},
	} {
		message, ok := UserMessage("    保留缩进\n", []model.MessagePart{attachment})
		if !ok || message.Content != "" || len(message.MultiContent) != 2 || message.MultiContent[0].Text != "    保留缩进\n" || message.MultiContent[1].ImageURL == nil {
			t.Fatalf("canonical message lost text or image: %+v", message)
		}
	}
	message, ok := UserMessage("纯文本", []model.MessagePart{{Type: "image", File: "local-file-id"}})
	if !ok || message.Content != "纯文本" || len(message.MultiContent) != 0 {
		t.Fatal("unresolved local image ID was sent as a model URL", message)
	}
}
