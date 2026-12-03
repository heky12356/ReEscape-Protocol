package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/gorilla/websocket"
)

func SendMsg(c *websocket.Conn, userID int64, msg string) error {
	result := DeliverReply(context.Background(), c, DeliveryRequest{
		UserID: userID,
		Reply:  msg,
	})
	if result.Status == DeliveryResultDelivered {
		return nil
	}
	if result.Error != "" {
		return fmt.Errorf("reply delivery %s: %s", result.Status, result.Error)
	}
	return fmt.Errorf("reply delivery %s", result.Status)
}

func BuildAssistantTranscript(reply string) string {
	chunks := ParseReplyChunks(reply)
	parts := make([]string, 0, len(chunks))

	for _, chunk := range chunks {
		if text := strings.TrimSpace(chunk.Text); text != "" {
			parts = append(parts, strings.TrimSpace(strings.Join(splitReplySegments(text), " ")))
		}
		if chunk.ImageAssetID != "" {
			parts = append(parts, "[图片]")
		}
	}

	if len(parts) == 0 {
		return strings.TrimSpace(StripReplyDirectives(reply))
	}

	return strings.Join(parts, " ")
}

func splitReplySegments(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	return splitExplicitReplySegments(trimmed)
}

const explicitReplySegmentDelimiter = "<SEG>"

// splitExplicitReplySegments keeps ordinary newlines in the message body.
// A delimiter must occupy its own line outside a fenced code block.
func splitExplicitReplySegments(text string) []string {
	if !strings.Contains(text, explicitReplySegmentDelimiter) {
		return []string{text}
	}
	lines := strings.SplitAfter(text, "\n")
	segments := make([]string, 0, 3)
	var current strings.Builder
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if isMarkdownFence(trimmed) {
			current.WriteString(line)
			inFence = !inFence
			continue
		}
		if !inFence && trimmed == explicitReplySegmentDelimiter {
			if segment := strings.TrimSpace(current.String()); segment != "" {
				segments = append(segments, segment)
			}
			current.Reset()
			continue
		}
		current.WriteString(line)
	}
	if segment := strings.TrimSpace(current.String()); segment != "" {
		segments = append(segments, segment)
	}
	if len(segments) == 0 {
		return []string{text}
	}
	return segments
}

func isMarkdownFence(trimmed string) bool {
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}
