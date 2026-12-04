package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"image/png"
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
	const imageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(imageBase64)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }))
	defer server.Close()
	imageURL := server.URL + "/question.png"
	provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
		return submittedReplyMessage(`{"segments":[{"text":"看到了图片"}]}`), nil
	}}
	runtime, _ := newFinalReplyTestRuntime(t, provider, 1)
	cfg := config.GetConfig()
	cfg.AiReplyModel, cfg.EnableVisionInput, cfg.AiModelAdapters = "deepseek-ai/DeepSeek-V4.1-Flash", false, nil
	turn := NewTurnContext(TurnInput{SessionID: "private:881122", UserID: 881122, Message: "这是什么？", ChatType: 1,
		Parts: []model.MessagePart{{Type: "image", File: imageURL}},
	})
	// The same normalized message can already exist in stored history. It should
	// be included once with the turn envelope; only the wire copy is inlined.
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
				if part.ImageURL.URL != "data:image/png;base64,"+imageBase64 {
					t.Fatal("image source was not inlined", part.ImageURL.URL)
				}
			}
			userText += part.Text
		}
	}
	if images != 1 || !strings.Contains(userText, "这是什么？") || !strings.Contains(userText, "Current Turn Context") {
		t.Fatalf("image or current-turn context was lost or duplicated: images=%d text=%s", images, userText)
	}
	if history.MultiContent[1].ImageURL.URL != imageURL || turn.Parts()[0].File != imageURL {
		t.Fatal("canonical image reference was changed")
	}
}

func TestRuntimeSamplesGIFForPrivateAndGroupChat(t *testing.T) {
	palette := color.Palette{color.Transparent, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 255}}
	animation := &gif.GIF{Config: image.Config{ColorModel: palette, Width: 2, Height: 2}, Delay: []int{10, 20}}
	for i := 1; i <= 2; i++ {
		frame := image.NewPaletted(image.Rect(0, 0, 2, 2), palette)
		for p := range frame.Pix {
			frame.Pix[p] = uint8(i)
		}
		animation.Image = append(animation.Image, frame)
	}
	var data bytes.Buffer
	if err := gif.EncodeAll(&data, animation); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data.Bytes()) }))
	defer server.Close()
	for _, session := range []struct {
		id       string
		chatType int
		groupID  int64
	}{{"private:881122", 1, 0}, {"group:933674904", 0, 933674904}} {
		t.Run(session.id, func(t *testing.T) {
			provider := &finalReplyProvider{respond: func(context.Context, int) (openai.ChatCompletionMessage, error) {
				return submittedReplyMessage(`{"segments":[{"text":"看到了动作变化"}]}`), nil
			}}
			runtime, _ := newFinalReplyTestRuntime(t, provider, 1)
			cfg := config.GetConfig()
			cfg.AiReplyModel, cfg.AiModelAdapters = "deepseek-flash", nil
			imageURL := server.URL + "/opaque"
			turn := NewTurnContext(TurnInput{SessionID: session.id, UserID: 881122, GroupID: session.groupID, ChatType: session.chatType, Message: "看看动作", Parts: []model.MessagePart{{Type: "image", URL: imageURL}}})
			history, _ := llmcontent.UserMessage(turn.Message(), turn.Parts())
			turn.frozenHistory = []openai.ChatCompletionMessage{history}
			result, err := runtime.RunTurn(context.Background(), turn)
			if err != nil || !result.ShouldSend || len(provider.requests) != 1 {
				t.Fatal("GIF turn failed or added model calls", err)
			}
			images, notes := 0, 0
			for _, message := range provider.requests[0].Messages {
				for _, part := range message.MultiContent {
					if strings.Contains(part.Text, "时间采样拼图") {
						notes++
					}
					if part.ImageURL == nil {
						continue
					}
					images++
					if !strings.HasPrefix(part.ImageURL.URL, "data:image/png;base64,") {
						t.Fatal("model still received GIF")
					}
					_, encoded, _ := strings.Cut(part.ImageURL.URL, ",")
					pngData, err := base64.StdEncoding.DecodeString(encoded)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := png.Decode(bytes.NewReader(pngData)); err != nil {
						t.Fatal("invalid output PNG", err)
					}
				}
			}
			if images != 1 || notes != 1 || history.MultiContent[1].ImageURL.URL != imageURL {
				t.Fatal("GIF duplicated or history overwritten")
			}
		})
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
