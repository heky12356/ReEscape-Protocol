package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/metrics"
	"project-yume/internal/model"
	"project-yume/internal/utils"
)

const maxForwardImages = 20

type oneBotAPICaller func(context.Context, string, any) (model.APIResponse, error)

type oneBotForwardResolver struct {
	call         oneBotAPICaller
	idField      string
	maxDepth     int
	maxNodes     int
	maxTextChars int
}

type forwardExpansion struct {
	parts        []model.MessagePart
	text         strings.Builder
	maxTextChars int
	textChars    int
	nodeCount    int
	imageCount   int
	truncated    bool
	stopped      bool
	visited      map[string]struct{}
}

type forwardReference struct {
	id             string
	preferredField string
}

type rawForwardNode struct {
	Sender     json.RawMessage `json:"sender"`
	Message    json.RawMessage `json:"message"`
	Content    json.RawMessage `json:"content"`
	RawMessage string          `json:"raw_message"`
}

func newOneBotForwardResolver(conn *websocket.Conn) *oneBotForwardResolver {
	cfg := config.GetConfig()
	timeout := time.Duration(cfg.OneBotForwardTimeoutMs) * time.Millisecond
	return &oneBotForwardResolver{
		call: func(ctx context.Context, action string, params any) (model.APIResponse, error) {
			return connect.CallAPIContext(ctx, conn, action, params, connect.APIWriteOptions{
				Timeout:             timeout,
				CancelWaitOnContext: true,
			})
		},
		idField:      cfg.OneBotForwardIDField,
		maxDepth:     cfg.OneBotForwardMaxDepth,
		maxNodes:     cfg.OneBotForwardMaxNodes,
		maxTextChars: cfg.OneBotForwardMaxTextChars,
	}
}

func (r *oneBotForwardResolver) Expand(ctx context.Context, response model.Response) []model.MessagePart {
	if r == nil || ctx.Err() != nil {
		return buildForwardFallbackParts(response)
	}
	expansion := &forwardExpansion{
		parts:        make([]model.MessagePart, 0),
		maxTextChars: r.maxTextChars,
		visited:      make(map[string]struct{}),
	}
	found := false
	for _, segment := range response.Message {
		if segment.Type != "forward" {
			continue
		}
		found = true
		reference, ok := forwardReferenceFromSegment(segment)
		if !ok {
			expansion.appendLine("[收到一条转发消息]")
			continue
		}
		r.resolve(ctx, expansion, reference, 1)
	}
	if !found {
		return buildIncomingMessageParts(response)
	}

	baseParts := buildMessageSegmentParts(response.Message)
	result := make([]model.MessagePart, 0, len(baseParts)+len(expansion.parts)+1)
	result = append(result, baseParts...)
	result = append(result, expansion.parts...)
	if text := strings.TrimSpace(expansion.text.String()); text != "" {
		result = append(result, model.MessagePart{Type: "text", Text: text})
	}
	return result
}

func buildForwardFallbackParts(response model.Response) []model.MessagePart {
	if !hasForwardSegment(response.Message) {
		return buildIncomingMessageParts(response)
	}
	parts := buildMessageSegmentParts(response.Message)
	return append(parts, model.MessagePart{Type: "text", Text: "[收到一条转发消息]"})
}

func (r *oneBotForwardResolver) resolve(ctx context.Context, expansion *forwardExpansion, reference forwardReference, depth int) {
	if expansion.stopped || ctx.Err() != nil {
		return
	}
	if reference.id == "" {
		expansion.appendLine("[收到一条转发消息]")
		return
	}
	if r.maxDepth <= 0 || depth > r.maxDepth {
		expansion.appendLine("[收到一条转发消息（嵌套层级已省略）]")
		return
	}
	if _, exists := expansion.visited[reference.id]; exists {
		expansion.appendLine("[收到一条循环引用的转发消息]")
		return
	}
	if expansion.nodeCount >= r.maxNodes {
		expansion.appendLine("[收到一条转发消息（已达到消息数量上限）]")
		expansion.truncated = true
		return
	}
	expansion.visited[reference.id] = struct{}{}
	defer delete(expansion.visited, reference.id)

	nodes, err := r.fetch(ctx, reference)
	if err != nil {
		metrics.IncCounter("bot_forward_expansions_total", "OneBot forwarded message expansion results.", map[string]string{"result": "failed"})
		utils.Warn("转发消息展开失败(id=%s): %v", reference.id, err)
		expansion.appendLine("[收到一条转发消息]")
		return
	}
	if len(nodes) == 0 {
		metrics.IncCounter("bot_forward_expansions_total", "OneBot forwarded message expansion results.", map[string]string{"result": "empty"})
		expansion.appendLine("[收到一条空的转发消息]")
		return
	}

	expansion.appendLine("[转发消息]")
	for _, node := range nodes {
		if expansion.nodeCount >= r.maxNodes {
			expansion.appendLine("[后续转发消息已省略：已达到数量上限]")
			expansion.truncated = true
			return
		}
		expansion.nodeCount++
		name := forwardSenderName(node.Sender)
		expansion.appendLine(fmt.Sprintf("%d. %s：", expansion.nodeCount, name))
		segments := forwardNodeSegments(node)
		for _, segment := range segments {
			if expansion.stopped || ctx.Err() != nil {
				return
			}
			switch segment.Type {
			case "text":
				expansion.appendLine(decodeIncomingSegmentValue(segment.Data["text"]))
			case "image":
				if expansion.imageCount >= maxForwardImages {
					expansion.appendLine("[更多转发图片已省略]")
					expansion.truncated = true
					continue
				}
				expansion.imageCount++
				expansion.appendLine(fmt.Sprintf("[转发图片 %d]", expansion.imageCount))
				expansion.parts = append(expansion.parts, model.MessagePart{
					Type: "image",
					URL:  decodeIncomingSegmentValue(segment.Data["url"]),
					File: decodeIncomingSegmentValue(segment.Data["file"]),
				})
			case "forward":
				forward, ok := forwardReferenceFromSegment(segment)
				if !ok {
					expansion.appendLine("[收到一条嵌套转发消息]")
					continue
				}
				r.resolve(ctx, expansion, forward, depth+1)
			case "at":
				target := decodeIncomingSegmentValue(segment.Data["qq"])
				if target != "" {
					expansion.appendLine("@" + target)
				}
			case "reply":
				expansion.appendLine("[引用了一条消息]")
			case "face":
				expansion.appendLine("[表情]")
			case "record":
				expansion.appendLine("[语音]")
			case "video":
				expansion.appendLine("[视频]")
			case "file":
				expansion.appendLine("[文件]")
			case "json", "xml":
				expansion.appendLine("[卡片消息]")
			default:
				if segment.Type != "" {
					expansion.appendLine("[" + segment.Type + "]")
				}
			}
		}
	}
	metrics.IncCounter("bot_forward_expansions_total", "OneBot forwarded message expansion results.", map[string]string{"result": "expanded"})
}

func (r *oneBotForwardResolver) fetch(ctx context.Context, reference forwardReference) ([]rawForwardNode, error) {
	fields := r.forwardIDFields(reference.preferredField)
	var lastErr error
	for _, field := range fields {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		response, err := r.call(ctx, "get_forward_msg", map[string]any{field: reference.id})
		if err != nil {
			lastErr = err
			continue
		}
		nodes, err := decodeForwardResponse(response.Data)
		if err != nil {
			lastErr = err
			continue
		}
		return nodes, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no supported forward id field")
	}
	return nil, lastErr
}

func (r *oneBotForwardResolver) forwardIDFields(preferred string) []string {
	switch r.idField {
	case "id":
		return []string{"id"}
	case "message_id":
		return []string{"message_id"}
	}
	first := preferred
	if first != "id" && first != "message_id" {
		first = "id"
	}
	candidates := []string{"id", "message_id"}
	if first == "message_id" {
		candidates = []string{"message_id", "id"}
	}
	return candidates
}

func forwardReferenceFromSegment(segment model.ReMessage) (forwardReference, bool) {
	if segment.Type != "forward" {
		return forwardReference{}, false
	}
	for _, field := range []string{"id", "message_id"} {
		id := decodeIncomingSegmentValue(segment.Data[field])
		if id != "" {
			return forwardReference{id: id, preferredField: field}, true
		}
	}
	return forwardReference{}, false
}

func (e *forwardExpansion) appendLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" || e.stopped {
		return
	}
	separatorChars := 0
	if e.text.Len() > 0 {
		separatorChars = 1
	}
	runes := []rune(line)
	remaining := e.maxTextChars - e.textChars - separatorChars
	if remaining <= 0 {
		e.stopped = true
		e.truncated = true
		return
	}
	if separatorChars > 0 {
		e.text.WriteByte('\n')
		e.textChars++
	}
	if len(runes) > remaining {
		marker := []rune("\n[转发内容过长，已截断]")
		bodyChars := remaining
		if len(marker) < remaining {
			bodyChars -= len(marker)
		}
		e.text.WriteString(string(runes[:bodyChars]))
		if bodyChars < remaining {
			e.text.WriteString(string(marker))
		}
		e.textChars = e.maxTextChars
		e.stopped = true
		e.truncated = true
		return
	}
	e.text.WriteString(line)
	e.textChars += len(runes)
}

func forwardSenderName(raw json.RawMessage) string {
	var sender model.Sender
	if len(raw) > 0 && json.Unmarshal(raw, &sender) == nil {
		if name := strings.TrimSpace(sender.Card); name != "" {
			return name
		}
		if name := strings.TrimSpace(sender.Nickname); name != "" {
			return name
		}
		if sender.User_id > 0 {
			return strconv.FormatInt(sender.User_id, 10)
		}
	}
	return "未知发送者"
}

func forwardNodeSegments(node rawForwardNode) []model.ReMessage {
	for _, raw := range []json.RawMessage{node.Message, node.Content} {
		if segments := decodeForwardSegments(raw); len(segments) > 0 {
			return segments
		}
	}
	if strings.TrimSpace(node.RawMessage) != "" {
		return parseCQMessageSegments(node.RawMessage)
	}
	return nil
}

func decodeForwardResponse(data json.RawMessage) ([]rawForwardNode, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("forward response has no data")
	}
	if strings.HasPrefix(trimmed, "[") {
		return decodeForwardNodeList(json.RawMessage(trimmed))
	}

	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return nil, fmt.Errorf("decode forward response data: %w", err)
	}
	for _, key := range []string{"messages", "message", "content"} {
		if raw := wrapper[key]; len(raw) > 0 {
			nodes, err := decodeForwardNodeList(raw)
			if err == nil && len(nodes) > 0 {
				return nodes, nil
			}
		}
	}
	return nil, fmt.Errorf("forward response data has no messages")
}

func decodeForwardNodeList(raw json.RawMessage) ([]rawForwardNode, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		var segment model.ReMessage
		if segmentErr := json.Unmarshal(raw, &segment); segmentErr == nil && segment.Type != "" {
			return []rawForwardNode{{Message: mustJSON([]model.ReMessage{segment})}}, nil
		}
		return nil, fmt.Errorf("decode forward messages: %w", err)
	}
	if len(items) == 0 {
		return []rawForwardNode{}, nil
	}

	segmentList := make([]model.ReMessage, 0, len(items))
	nodes := make([]rawForwardNode, 0, len(items))
	for _, item := range items {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(item, &probe); err != nil {
			var text string
			if json.Unmarshal(item, &text) == nil {
				nodes = append(nodes, rawForwardNode{
					Message: mustJSON([]model.ReMessage{textMessageSegment(text)}),
				})
			}
			continue
		}
		if _, hasType := probe["type"]; hasType {
			var segment model.ReMessage
			if json.Unmarshal(item, &segment) == nil {
				segmentList = append(segmentList, segment)
				continue
			}
		}
		var node rawForwardNode
		if err := json.Unmarshal(item, &node); err == nil {
			nodes = append(nodes, node)
		}
	}
	if len(segmentList) > 0 {
		nodes = append([]rawForwardNode{{Message: mustJSON(segmentList)}}, nodes...)
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("forward messages contain no nodes")
	}
	return nodes, nil
}

func decodeForwardSegments(raw json.RawMessage) []model.ReMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var segments []model.ReMessage
	if json.Unmarshal(raw, &segments) == nil {
		return segments
	}
	var segment model.ReMessage
	if json.Unmarshal(raw, &segment) == nil && segment.Type != "" {
		return []model.ReMessage{segment}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return parseCQMessageSegments(text)
	}
	return nil
}

func parseCQMessageSegments(raw string) []model.ReMessage {
	result := make([]model.ReMessage, 0)
	for len(raw) > 0 {
		start := strings.Index(raw, "[CQ:")
		if start < 0 {
			if strings.TrimSpace(raw) != "" {
				result = append(result, textMessageSegment(raw))
			}
			break
		}
		if prefix := raw[:start]; strings.TrimSpace(prefix) != "" {
			result = append(result, textMessageSegment(prefix))
		}
		end := strings.IndexByte(raw[start:], ']')
		if end < 0 {
			result = append(result, textMessageSegment(raw[start:]))
			break
		}
		end += start
		params := utils.ParseCQParams(raw[start : end+1])
		if len(params) > 0 {
			data := make(map[string]json.RawMessage, len(params)-1)
			for key, value := range params {
				if key == "type" {
					continue
				}
				data[key] = mustJSON(value)
			}
			result = append(result, model.ReMessage{Type: params["type"], Data: data})
		}
		raw = raw[end+1:]
	}
	return result
}

func textMessageSegment(text string) model.ReMessage {
	return model.ReMessage{Type: "text", Data: map[string]json.RawMessage{"text": mustJSON(text)}}
}

func mustJSON(value any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}
