// Package llmcontent preserves inbound text and image references in canonical
// messages. Model capability checks belong to the request adapter, not history.
package llmcontent

import (
	"strings"

	"project-yume/internal/model"

	openai "github.com/sashabaranov/go-openai"
)

func UserMessage(text string, attachments []model.MessagePart) (openai.ChatCompletionMessage, bool) {
	message := openai.ChatCompletionMessage{Role: openai.ChatMessageRoleUser, Content: text}
	parts := make([]openai.ChatMessagePart, 0, len(attachments)+1)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, openai.ChatMessagePart{Type: openai.ChatMessagePartTypeText, Text: text})
	}
	for _, attachment := range attachments {
		source := ImageSource(attachment)
		if source != "" {
			parts = append(parts, openai.ChatMessagePart{Type: openai.ChatMessagePartTypeImageURL, ImageURL: &openai.ChatMessageImageURL{URL: source}})
		}
	}
	if len(parts) > 0 && parts[len(parts)-1].Type == openai.ChatMessagePartTypeImageURL {
		message.Content, message.MultiContent = "", parts
		return message, true
	}
	return message, strings.TrimSpace(text) != ""
}

func ImageSource(attachment model.MessagePart) string {
	if attachment.Type != "image" {
		return ""
	}
	if source := strings.TrimSpace(attachment.URL); source != "" {
		return source
	}
	source := strings.TrimSpace(attachment.File)
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") || strings.HasPrefix(source, "data:image/") {
		return source
	}
	return ""
}
