package service

import (
	"encoding/json"
	"strings"
	"unicode"
)

// SplitFallbackReply is used only when the model fails to submit structured
// message boundaries. Explicit segments and formatted blocks stay intact;
// ordinary chat is split at line and sentence boundaries, with overflow merged.
func SplitFallbackReply(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	segments := splitExplicitReplySegments(text)
	if len(segments) == 1 && !HasComplexReplyFormatting(text) {
		segments = nil
		for _, line := range strings.Split(text, "\n") {
			runes := []rune(strings.TrimSpace(line))
			start := 0
			for i := 0; i < len(runes); i++ {
				if !strings.ContainsRune("。！？!?", runes[i]) &&
					!(runes[i] == '.' && (i+1 == len(runes) || unicode.IsSpace(runes[i+1]))) {
					continue
				}
				end := i + 1
				for end < len(runes) && strings.ContainsRune("。！？!?….”’」』）》）\"')", runes[end]) {
					end++
				}
				if segment := strings.TrimSpace(string(runes[start:end])); segment != "" {
					segments = append(segments, segment)
				}
				start, i = end, end-1
			}
			if segment := strings.TrimSpace(string(runes[start:])); segment != "" {
				segments = append(segments, segment)
			}
		}
	}
	const maxSegments = 3
	if len(segments) > maxSegments {
		segments = append(segments[:maxSegments-1], strings.Join(segments[maxSegments-1:], "\n"))
	}
	return segments
}

// HasComplexReplyFormatting reports structures that the rule-based splitter
// deliberately keeps intact. The agent uses the same signal when deciding
// whether a one-segment draft needs a semantic segmentation check.
func HasComplexReplyFormatting(text string) bool {
	trimmed := strings.TrimSpace(text)
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
		return true
	}
	for _, marker := range []string{"`", "~~~", "$", "\\(", "\\[", "http://", "https://", "www.", "](", "[[image:"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "    ") {
			return true
		}
		for _, prefix := range []string{"#", ">", "|", "- ", "* ", "+ "} {
			if strings.HasPrefix(trimmed, prefix) {
				return true
			}
		}
		index := 0
		for index < len(trimmed) && trimmed[index] >= '0' && trimmed[index] <= '9' {
			index++
		}
		if index > 0 && index+1 < len(trimmed) &&
			(trimmed[index] == '.' || trimmed[index] == ')') && trimmed[index+1] == ' ' {
			return true
		}
	}
	return false
}
