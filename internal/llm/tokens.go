package llm

import (
	"encoding/json"

	openai "github.com/sashabaranov/go-openai"
)

// EstimateTextTokens is conservative and independent of provider tokenizers.
func EstimateTextTokens(text string) int {
	ascii, other := 0, 0
	for _, r := range text {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+2)/3 + 2*other
}
func EstimateRequestTokens(messages []openai.ChatCompletionMessage, definitions []openai.Tool) int {
	data, _ := json.Marshal(definitions)
	total := 16 + EstimateTextTokens(string(data))
	for _, msg := range messages {
		total += 8 + EstimateTextTokens(msg.Content) + EstimateTextTokens(msg.Name)
		calls, _ := json.Marshal(msg.ToolCalls)
		total += EstimateTextTokens(string(calls))
		for _, part := range msg.MultiContent {
			if part.Type == openai.ChatMessagePartTypeImageURL {
				total += 2048
			} else {
				total += EstimateTextTokens(part.Text)
			}
		}
	}
	return total
}
