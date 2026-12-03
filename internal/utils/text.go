package utils

import (
	"regexp"
	"strings"
)

// CleanThinkTag 清除 <think> 标签及其内容
func CleanThinkTag(content string) string {
	return strings.TrimSpace(StripThinkTags(content))
}

// StripThinkTags removes model reasoning without changing visible whitespace.
func StripThinkTags(content string) string {
	// 移除 <think>...</think> 标签及其内容（支持跨行）
	re := regexp.MustCompile(`(?s)<think>.*?</think>`)
	cleaned := re.ReplaceAllString(content, "")

	// 移除可能单独存在的标签（以防万一模型输出不完整）
	cleaned = strings.ReplaceAll(cleaned, "<think>", "")
	cleaned = strings.ReplaceAll(cleaned, "</think>", "")

	return cleaned
}
