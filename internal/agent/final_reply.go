package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"project-yume/internal/service"

	openai "github.com/sashabaranov/go-openai"
)

const SubmitChatReplyToolName = "submit_chat_reply"

func fallbackChatReply(draft, reason string) FinalReply {
	// Some compatible providers return the function arguments as plain text.
	// Recover their explicit segments rather than showing the envelope to users.
	if reply, err := parseSubmittedChatReply(openai.ToolCall{Function: openai.FunctionCall{Arguments: draft}}); err == nil {
		reply.FallbackReason = reason
		return reply
	}
	texts := service.SplitFallbackReply(draft)
	segments := make([]ReplySegment, 0, len(texts))
	for _, text := range texts {
		segments = append(segments, ReplySegment{Text: text})
	}
	return FinalReply{
		Content: strings.Join(texts, "\n"), Segments: segments,
		Structured: true, FallbackReason: reason,
	}
}

func SubmitChatReplyTool() openai.Tool {
	return openai.Tool{
		Type: openai.ToolTypeFunction,
		Function: &openai.FunctionDefinition{
			Name:        SubmitChatReplyToolName,
			Description: "提交用户可见的最终聊天回复。文字内容原样保留换行、$、Markdown、公式和代码；segments 决定实际发送的消息边界，不再使用 $ 或换行拆分。",
			Parameters: json.RawMessage(`{
				"type":"object",
				"properties":{
					"reply_to_message_id":{
						"type":"integer",
						"description":"可选。要引用的入站 OneBot 消息 ID；只有需要明确回复某条消息时填写。"
					},
					"segments":{
						"type":"array",
						"minItems":1,
						"maxItems":3,
						"items":{
							"type":"object",
							"properties":{
								"text":{
									"type":"string",
									"description":"这一段用户可见正文，保留原始换行和符号。"
								},
								"mentions":{
									"type":"array",
									"items":{"type":"integer"},
									"description":"可选。本段需要原生 @ 的 QQ 号；普通群聊通常留空。"
								}
							},
							"required":["text"],
							"additionalProperties":false
						}
					}
				},
				"required":["segments"],
				"additionalProperties":false
			}`),
		},
	}
}

type submittedChatReply struct {
	ReplyToMessageID int64          `json:"reply_to_message_id,omitempty"`
	Segments         []ReplySegment `json:"segments"`
}

func parseSubmittedChatReply(call openai.ToolCall) (FinalReply, error) {
	raw := strings.TrimSpace(call.Function.Arguments)
	var submitted submittedChatReply
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&submitted); err != nil {
		return FinalReply{}, fmt.Errorf("decode %s arguments: %w", SubmitChatReplyToolName, err)
	}
	// Some compatible gateways append the model's native DSML envelope after
	// already decoding its arguments. Only accept that known transport suffix;
	// the JSON object remains authoritative and the envelope is never executed.
	trailer := strings.TrimSpace(raw[decoder.InputOffset():])
	if trailer != "" && !isDeepSeekToolTrailer(trailer) {
		return FinalReply{}, fmt.Errorf("%s arguments must contain a single JSON object", SubmitChatReplyToolName)
	}
	if submitted.ReplyToMessageID < 0 {
		return FinalReply{}, fmt.Errorf("%s reply_to_message_id must not be negative", SubmitChatReplyToolName)
	}
	if len(submitted.Segments) == 0 || len(submitted.Segments) > 3 {
		return FinalReply{}, fmt.Errorf("%s requires 1-3 segments", SubmitChatReplyToolName)
	}
	segments := make([]ReplySegment, 0, len(submitted.Segments))
	textParts := make([]string, 0, len(submitted.Segments))
	for index, segment := range submitted.Segments {
		text := segment.Text
		if strings.TrimSpace(text) == "" {
			return FinalReply{}, fmt.Errorf("%s segment %d is empty", SubmitChatReplyToolName, index)
		}
		mentions := make([]int64, 0, len(segment.Mentions))
		seen := make(map[int64]struct{}, len(segment.Mentions))
		for _, userID := range segment.Mentions {
			if userID <= 0 {
				return FinalReply{}, fmt.Errorf("%s segment %d has invalid mention %d", SubmitChatReplyToolName, index, userID)
			}
			if _, exists := seen[userID]; exists {
				continue
			}
			seen[userID] = struct{}{}
			mentions = append(mentions, userID)
		}
		segments = append(segments, ReplySegment{Text: text, Mentions: mentions})
		textParts = append(textParts, text)
	}
	return FinalReply{
		Content:          strings.Join(textParts, "\n"),
		Segments:         segments,
		ReplyToMessageID: submitted.ReplyToMessageID,
		Structured:       true,
	}, nil
}

func isDeepSeekToolTrailer(trailer string) bool {
	trailer = strings.TrimSpace(strings.TrimPrefix(trailer, "</think>"))
	return strings.HasPrefix(trailer, "<｜DSML｜calls>") &&
		strings.HasSuffix(trailer, "</｜DSML｜calls>")
}
