package llm

import (
	"strings"

	"project-yume/internal/config"
	"project-yume/internal/modeladapter"
)

func modelInputOptions() modeladapter.Options {
	cfg := config.GetConfig()
	return modeladapter.Options{
		Rules: cfg.AiModelAdapters, LegacyImageInput: cfg.EnableVisionInput, ImageDetail: cfg.VisionImageDetail,
	}
}

// SupportsImageInput exposes a capability, without requiring callers to know a
// provider's naming conventions or how its wire request is constructed.
func SupportsImageInput(model string) bool {
	if strings.TrimSpace(model) == "" {
		model = config.GetConfig().AiModel
	}
	return modeladapter.Resolve(model, modelInputOptions()).ImageInput
}
