// Package modeladapter prepares canonical chat messages for a model's input
// capabilities. It has no dependency on agents, configuration, or transports.
package modeladapter

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"

	openai "github.com/sashabaranov/go-openai"
)

// Rule overrides automatic selection for an exact model ID or a glob pattern.
// Exact matches win over patterns; equally specific matches use the first rule.
type Rule struct {
	Model      string `json:"model"`
	Adapter    string `json:"adapter,omitempty"`
	ImageInput *bool  `json:"imageInput,omitempty"`
}

type Options struct {
	Rules            []Rule
	LegacyImageInput bool
	ImageDetail      string
}

type Selection struct {
	Adapter    string
	ImageInput bool
}

func ValidateRules(rules []Rule) error {
	for i, rule := range rules {
		if strings.TrimSpace(rule.Model) == "" {
			return fmt.Errorf("model adapter rule %d requires a model", i+1)
		}
		if _, err := path.Match(rule.Model, ""); err != nil {
			return fmt.Errorf("model adapter rule %d has an invalid model pattern", i+1)
		}
		switch strings.ToLower(strings.TrimSpace(rule.Adapter)) {
		case "", "auto", "deepseek", "openai":
		default:
			return fmt.Errorf("model adapter rule %d: adapter must be auto, deepseek or openai", i+1)
		}
	}
	return nil
}

func Resolve(model string, options Options) Selection {
	fullName := strings.ToLower(strings.TrimSpace(model))
	name := path.Base(fullName)
	selected := Selection{Adapter: "openai", ImageInput: options.LegacyImageInput}
	if strings.HasPrefix(name, "deepseek-") {
		selected = Selection{Adapter: "deepseek", ImageInput: deepSeekImageModel(name)}
	}
	best, specificity := -1, 0
	for i, rule := range options.Rules {
		pattern := strings.ToLower(strings.TrimSpace(rule.Model))
		score := 0
		switch {
		case pattern == fullName:
			score = 3
		case pattern == name:
			score = 2
		default:
			fullMatch, _ := path.Match(pattern, fullName)
			nameMatch, _ := path.Match(pattern, name)
			if fullMatch || nameMatch {
				score = 1
			}
		}
		if score > specificity {
			best, specificity = i, score
		}
	}
	if best >= 0 {
		rule := options.Rules[best]
		if adapter := strings.ToLower(strings.TrimSpace(rule.Adapter)); adapter != "" && adapter != "auto" {
			selected.Adapter = adapter
		}
		if rule.ImageInput != nil {
			selected.ImageInput = *rule.ImageInput
		}
	}
	return selected
}

func deepSeekImageModel(name string) bool {
	// Official Flash aliases and the versioned names commonly used by gateways.
	// Other DeepSeek series remain text-only unless explicitly overridden.
	for _, family := range []string{"deepseek-flash", "deepseek-v4-flash", "deepseek-v4.1-flash"} {
		if name == family || strings.HasPrefix(name, family+"-") {
			return true
		}
	}
	return false
}

// Prepare builds the wire-ready Chat Completions request without modifying the
// source transcript. Other protocols can implement their own request adapter at
// this boundary; callers only supply canonical text and image references.
func Prepare(request openai.ChatCompletionRequest, options Options) (openai.ChatCompletionRequest, error) {
	return PrepareContext(context.Background(), request, options)
}

// PrepareContext also fetches local HTTP images using the caller's cancellation
// context. Only the outgoing copy receives image data; history keeps its URLs.
func PrepareContext(ctx context.Context, request openai.ChatCompletionRequest, options Options) (openai.ChatCompletionRequest, error) {
	if err := ValidateRules(options.Rules); err != nil {
		return request, err
	}
	selection := Resolve(request.Model, options)
	images := localImageLoader{cache: make(map[string]string)}
	request.Messages = append([]openai.ChatCompletionMessage(nil), request.Messages...)
	for i, message := range request.Messages {
		if len(message.MultiContent) == 0 {
			continue
		}
		parts := make([]openai.ChatMessagePart, 0, len(message.MultiContent)+1)
		if message.Content != "" {
			parts = append(parts, openai.ChatMessagePart{Type: openai.ChatMessagePartTypeText, Text: message.Content})
		}
		onlyText := true
		for j, part := range message.MultiContent {
			if part.Type == openai.ChatMessagePartTypeImageURL {
				if !selection.ImageInput {
					parts = append(parts, openai.ChatMessagePart{Type: openai.ChatMessagePartTypeText, Text: "[图片：当前模型未启用图像输入]"})
					continue
				}
				if selection.Adapter == "deepseek" && message.Role == openai.ChatMessageRoleAssistant {
					return request, fmt.Errorf("deepseek does not support images in assistant messages (message %d)", i)
				}
				if part.ImageURL == nil || !validImageSource(part.ImageURL.URL) {
					return request, fmt.Errorf("invalid image source at message %d part %d: use an HTTP(S) URL or image data URL", i, j)
				}
				image := *part.ImageURL
				image.URL = strings.TrimSpace(image.URL)
				var err error
				image.URL, err = images.inline(ctx, image.URL)
				if err != nil {
					return request, fmt.Errorf("image at message %d part %d: %w", i, j, err)
				}
				if image.Detail == "" {
					image.Detail = openai.ImageURLDetail(strings.ToLower(strings.TrimSpace(options.ImageDetail)))
				}
				if image.Detail == "" {
					image.Detail = openai.ImageURLDetailAuto
				}
				if selection.Adapter == "openai" && image.Detail == "original" {
					image.Detail = openai.ImageURLDetailHigh
				}
				part.ImageURL = &image
			}
			onlyText = onlyText && part.Type == openai.ChatMessagePartTypeText
			parts = append(parts, part)
		}
		message.Content, message.MultiContent = "", parts
		if onlyText {
			texts := make([]string, 0, len(parts))
			for _, part := range parts {
				texts = append(texts, part.Text)
			}
			message.Content, message.MultiContent = strings.Join(texts, "\n"), nil
		}
		request.Messages[i] = message
	}
	return request, nil
}

func validImageSource(source string) bool {
	source = strings.TrimSpace(source)
	if strings.HasPrefix(source, "data:image/") {
		header, data, ok := strings.Cut(source, ",")
		return ok && strings.HasSuffix(header, ";base64") && data != ""
	}
	parsed, err := url.Parse(source)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}
