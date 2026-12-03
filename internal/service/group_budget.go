package service

import (
	"encoding/json"
	"fmt"

	"project-yume/internal/config"
	"project-yume/internal/llm"
	"project-yume/internal/memory"
	"project-yume/internal/storage"

	openai "github.com/sashabaranov/go-openai"
)

func groupLearningRequest(events []storage.GroupEvent, known []memory.LearnedStyle, cfg *config.Config) (openai.ChatCompletionRequest, error) {
	sources := boundedGroupSources(events, cfg.GroupChat)
	references := expressionReferences(known[:min(8, len(known))])
	voice := memoryExcerpt(config.CurrentPromptSections().CharacterPrompt, 1000)
	output := min(2200, max(256, cfg.ContextWindowTokens/4))
	for {
		data, _ := json.Marshal(map[string]any{"messages": sources, "known": references, "character_voice": voice})
		req := openai.ChatCompletionRequest{Messages: []openai.ChatCompletionMessage{{Role: "system", Content: groupLearningPrompt}, {Role: "user", Content: string(data)}}, MaxTokens: output, Temperature: .1, N: 1}
		if llm.EstimateRequestTokens(req.Messages, nil)+output <= cfg.ContextWindowTokens {
			return req, nil
		}
		// Never summarize evidence. Reduce optional references and original excerpts.
		if len(references) > 0 {
			references = references[:len(references)/2]
			continue
		}
		if voice != "" {
			voice = ""
			continue
		}
		reduced := false
		for i := range sources {
			r := []rune(sources[i].Text)
			if len(r) > 32 {
				sources[i].Text = string(r[:max(32, len(r)/2)])
				reduced = true
			}
		}
		if !reduced {
			return req, fmt.Errorf("group learning fixed input exceeds context window")
		}
	}
}
