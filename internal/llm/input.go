package llm

import (
	"strings"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/modeladapter"
)

func modelInputOptions() modeladapter.Options {
	cfg := config.GetConfig()
	return modeladapter.Options{
		Rules: cfg.AiModelAdapters, LegacyImageInput: cfg.EnableVisionInput, ImageDetail: cfg.VisionImageDetail,
		Images: modeladapter.ImageOptions{
			BaseURL:         cfg.OneBotImageEndpoint(),
			AccessToken:     cfg.Token,
			AttemptTimeout:  time.Duration(cfg.OneBotImageAttemptTimeoutMs) * time.Millisecond,
			TotalTimeout:    time.Duration(cfg.OneBotImageTotalTimeoutMs) * time.Millisecond,
			FailureCooldown: time.Duration(cfg.OneBotImageFailureCooldownMs) * time.Millisecond,
		},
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
