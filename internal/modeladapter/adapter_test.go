package modeladapter

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

func boolValue(value bool) *bool { return &value }

const testPNGDataURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

func imageRequest(model string) openai.ChatCompletionRequest {
	return openai.ChatCompletionRequest{Model: model, Messages: []openai.ChatCompletionMessage{{
		Role: openai.ChatMessageRoleUser,
		MultiContent: []openai.ChatMessagePart{
			{Type: openai.ChatMessagePartTypeText, Text: "看看图片"},
			{Type: openai.ChatMessagePartTypeImageURL, ImageURL: &openai.ChatMessageImageURL{URL: testPNGDataURL}},
		},
	}}}
}

func TestPrepareSelectsImageCapabilitiesWithoutChangingHistory(t *testing.T) {
	for _, test := range []struct {
		model   string
		legacy  bool
		rules   []Rule
		image   bool
		adapter string
	}{
		{model: "deepseek-flash", image: true, adapter: "deepseek"},
		{model: "deepseek-v4-flash-vision-exp", image: true, adapter: "deepseek"},
		{model: "deepseek-ai/DeepSeek-V4.1-Flash", image: true, adapter: "deepseek"},
		{model: "deepseek-v4.1-flash-1017", image: true, adapter: "deepseek"},
		{model: "deepseek-v4-pro", legacy: true, adapter: "deepseek"},
		{model: "deepseek-chat", legacy: true, adapter: "deepseek"},
		{model: "deepseek-reasoner", legacy: true, adapter: "deepseek"},
		{model: "deepseek-ai/DeepSeek-V3.2", legacy: true, adapter: "deepseek"},
		{model: "unrecognized-model", adapter: "openai"},
		{model: "legacy-vision", legacy: true, image: true, adapter: "openai"},
		{model: "gateway-alias", rules: []Rule{{Model: "gateway-alias", Adapter: "deepseek", ImageInput: boolValue(true)}}, image: true, adapter: "deepseek"},
		{model: "deepseek-flash", rules: []Rule{{Model: "deepseek-*", ImageInput: boolValue(false)}}, adapter: "deepseek"},
	} {
		t.Run(test.model, func(t *testing.T) {
			request := imageRequest(test.model)
			before, _ := json.Marshal(request)
			options := Options{Rules: test.rules, LegacyImageInput: test.legacy, ImageDetail: "low"}
			prepared, err := Prepare(request, options)
			if err != nil {
				t.Fatal(err)
			}
			if selected := Resolve(test.model, options); selected.Adapter != test.adapter || selected.ImageInput != test.image {
				t.Fatalf("unexpected selection: %+v", selected)
			}
			encoded, err := json.Marshal(prepared)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Model    string                              `json:"model"`
				Messages []struct{ Content json.RawMessage } `json:"messages"`
			}
			if err := json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.Model != test.model {
				t.Fatal("gateway model ID was rewritten")
			}
			if test.image {
				var blocks []struct {
					Type     string                       `json:"type"`
					ImageURL struct{ URL, Detail string } `json:"image_url"`
				}
				if err := json.Unmarshal(wire.Messages[0].Content, &blocks); err != nil || len(blocks) != 2 || blocks[1].Type != "image_url" || blocks[1].ImageURL.URL != testPNGDataURL || blocks[1].ImageURL.Detail != "low" {
					t.Fatalf("invalid image wire format: %s %v", encoded, err)
				}
			} else if strings.Contains(string(encoded), "image_url") || !strings.Contains(prepared.Messages[0].Content, "看看图片") || !strings.Contains(prepared.Messages[0].Content, "[图片") {
				t.Fatalf("text-only request lost text or retained image blocks: %s", encoded)
			}
			after, _ := json.Marshal(request)
			if string(before) != string(after) {
				t.Fatal("preparing a request modified the source history")
			}
		})
	}
}

func TestModelOverridesPreferExactIDsThenBasenamesThenFirstPattern(t *testing.T) {
	options := Options{Rules: []Rule{
		{Model: "*", ImageInput: boolValue(false)},
		{Model: "DEEPSEEK-V4.1-FLASH", ImageInput: boolValue(true)},
		{Model: "vendor/deepseek-v4.1-flash", Adapter: "openai", ImageInput: boolValue(false)},
	}}
	if got := Resolve("deepseek-ai/DeepSeek-V4.1-Flash", options); !got.ImageInput || got.Adapter != "deepseek" {
		t.Fatal("basename override did not beat wildcard", got)
	}
	if got := Resolve("vendor/DeepSeek-V4.1-Flash", options); got.ImageInput || got.Adapter != "openai" {
		t.Fatal("full ID did not beat basename override", got)
	}
	options.Rules = []Rule{{Model: "deepseek-*", ImageInput: boolValue(false)}, {Model: "*flash*", ImageInput: boolValue(true)}}
	if got := Resolve("deepseek-flash", options); got.ImageInput {
		t.Fatal("later wildcard unexpectedly overrode the first match")
	}
}

func TestPrepareAcceptsDataURLAndPreservesToolHistory(t *testing.T) {
	request := imageRequest("deepseek-flash")
	request.Messages[0].MultiContent[1].ImageURL.URL = testPNGDataURL
	request.Messages = append(request.Messages,
		openai.ChatCompletionMessage{Role: "assistant", ToolCalls: []openai.ToolCall{{ID: "lookup", Type: openai.ToolTypeFunction, Function: openai.FunctionCall{Name: "get_state", Arguments: `{}`}}}},
		openai.ChatCompletionMessage{Role: "tool", ToolCallID: "lookup", Content: "done"},
	)
	prepared, err := Prepare(request, Options{})
	if err != nil || prepared.Messages[0].MultiContent[1].ImageURL.Detail != "auto" || !reflect.DeepEqual(request.Messages[1:], prepared.Messages[1:]) {
		t.Fatalf("image adaptation changed the tool loop: %+v %v", prepared, err)
	}
}

func TestPrepareRejectsInvalidConfigurationAndImageSources(t *testing.T) {
	for _, rules := range [][]Rule{{{Model: ""}}, {{Model: "["}}, {{Model: "*", Adapter: "typo"}}} {
		if _, err := Prepare(imageRequest("deepseek-flash"), Options{Rules: rules}); err == nil {
			t.Fatal("invalid adapter configuration was accepted", rules)
		}
	}
	for _, source := range []string{"file:///secret.png", "https://", "data:image/png;base64,", "relative.png"} {
		request := imageRequest("deepseek-flash")
		request.Messages[0].MultiContent[1].ImageURL.URL = source
		if prepared, err := Prepare(request, Options{}); err != nil || !strings.Contains(prepared.Messages[0].Content, "暂时无法读取") {
			t.Fatal("invalid image source did not become a placeholder", source, err)
		}
	}
	request := imageRequest("deepseek-flash")
	request.Messages[0].Role = "assistant"
	if _, err := Prepare(request, Options{}); err == nil || !strings.Contains(err.Error(), "assistant") {
		t.Fatal("DeepSeek assistant images must be rejected before HTTP", err)
	}
}
