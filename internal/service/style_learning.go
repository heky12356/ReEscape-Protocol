package service

import (
	"regexp"
	"strings"

	"project-yume/internal/memory"
)

var sceneStyleTeaching = regexp.MustCompile(`^以后在(.{1,20}?)(?:的时候|时)[，, ]*(.+)$`)
var quotedStyleTeaching = regexp.MustCompile(`^(?:学一下这个说法|以后用这个说法)[：: ]*[「“"](.+)[」”"]$`)

// LearnInteractionStyle is the deterministic fallback for obvious teaching.
// Semantic observation and natural feedback are handled by AnalyzeInteractionStyle.
func LearnInteractionStyle(character string, userID int64, sessionID, message, previousDeliveredReply string) {
	text := strings.TrimSpace(message)
	if containsExact(strings.TrimRight(text, "。！! "), "忘掉学到的说话方式", "不要再用学过的口吻") {
		memory.GetStyleManager().Withdraw(character, userID, sessionID, text)
		memory.GetProfileManager().ApplyPatch(userID, memory.ProfilePatch{ClearTone: true, ClearReplyStyle: true, ClearRelationship: true})
		return
	}
	negative := containsExact(strings.TrimRight(text, "。！! "), "别用这种语气", "不要这种语气", "不要这样说", "别再这样说", "不喜欢这种说法")
	if negative && previousDeliveredReply != "" {
		memory.GetStyleManager().RejectLastReply(character, userID, sessionID, previousDeliveredReply, text)
	}
	item := memory.LearnedStyle{Character: character, UserID: userID, SessionID: sessionID, Source: text, SourceKind: "explicit_teaching"}
	if match := quotedStyleTeaching.FindStringSubmatch(text); len(match) > 1 {
		item.Dimension, item.Rule, item.Example = "expression", "在合适语境参考用户明确教的说法，保持角色设定", match[1]
		memory.GetStyleManager().Learn(item)
		return
	}
	if match := sceneStyleTeaching.FindStringSubmatch(text); len(match) > 2 && containsAny(match[2], "说话", "回复", "语气", "口吻", "说法", "表达") {
		item.Dimension, item.Rule, item.Cues = "scene:"+match[1], text, []string{match[1]}
		memory.GetStyleManager().Learn(item)
		return
	}
	// Explicit style directives are kept verbatim rather than inferred as traits.
	if isDirectStyleInstruction(text) {
		patch, _ := ExtractStructuredMemory(text)
		learned := false
		for _, part := range []struct{ dimension, value, prefix string }{{"tone", patch.PreferredTone, "语气保持"}, {"length", patch.ReplyStyle, "回复风格保持"}, {"relationship", patch.RelationshipStyle, "互动方式保持"}} {
			if part.value != "" {
				item.Dimension, item.Rule = part.dimension, part.prefix+part.value
				memory.GetStyleManager().Learn(item)
				learned = true
			}
		}
		if learned {
			return
		}
		if (strings.HasPrefix(text, "以后说话") || strings.HasPrefix(text, "以后回复") || strings.HasPrefix(text, "以后用这种说法") || strings.HasPrefix(text, "学一下这个说法")) && len([]rune(text)) <= 200 {
			item.Dimension, item.Rule = "expression", text
		}
	}
	if item.Rule != "" {
		memory.GetStyleManager().Learn(item)
		return
	}
	feedback := strings.TrimRight(text, "。！!~～ ")
	if previousDeliveredReply != "" && containsExact(feedback, "就用这个语气", "以后就这样说", "这个说法我喜欢", "我喜欢你这样的语气", "这种口吻很好", "这个表达很好") {
		item.Dimension, item.Rule, item.Example, item.SourceKind = "example", "参考被用户明确认可的表达节奏和语气，不复述样例事实", previousDeliveredReply, "positive_feedback"
		memory.GetStyleManager().Learn(item)
	}
}

func containsExact(text string, choices ...string) bool {
	for _, choice := range choices {
		if text == choice {
			return true
		}
	}
	return false
}

func isDirectStyleInstruction(text string) bool {
	if containsAny(text, "如果", "假如", "比如", "例如", "是不是", "是什么意思", "不要温柔", "不要直接", "不想让你", "不要说话", "别说话") {
		return false
	}
	for _, prefix := range []string{"以后", "你以后", "请", "希望你", "你能", "能不能", "你可以", "你说话", "说话", "回复", "语气", "口吻", "像朋友", "简短一点", "直接一点", "温柔一点", "说短一点"} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}
