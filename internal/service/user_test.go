package service

import (
	"encoding/json"
	"testing"

	"project-yume/internal/config"
)

func TestParseOutboundMessagesExpandsTextImagesAndSegments(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.EnableSpaceSegmentDelimiter
	cfg.EnableSpaceSegmentDelimiter = false
	defer func() { cfg.EnableSpaceSegmentDelimiter = previous }()

	items := ParseOutboundMessages("给你这张[[image:hamster_glasses]]晚安$早点睡")
	if len(items) != 4 {
		t.Fatalf("expected 4 outbound items, got %d", len(items))
	}
	if items[0].Kind != "text" || items[0].Content != "给你这张" {
		t.Fatalf("unexpected first item: %#v", items[0])
	}
	if items[1].Kind != "image" || items[1].AssetID != "hamster_glasses" {
		t.Fatalf("unexpected image item: %#v", items[1])
	}
	if items[2].Content != "晚安" || items[3].Content != "早点睡" {
		t.Fatalf("unexpected text items: %#v", items)
	}
}

func TestParseMessageIDAcceptsNumberAndString(t *testing.T) {
	for _, raw := range []string{`{"message_id":123}`, `{"message_id":"456"}`} {
		if got := parseMessageID(json.RawMessage(raw)); got == 0 {
			t.Fatalf("expected message id from %s", raw)
		}
	}
}

func TestSplitReplySegmentsDollarByDefault(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.EnableSpaceSegmentDelimiter
	cfg.EnableSpaceSegmentDelimiter = false
	defer func() {
		cfg.EnableSpaceSegmentDelimiter = previous
	}()

	segments := splitReplySegments("第一句$第二句$第三句")
	if len(segments) != 3 {
		t.Fatalf("expected 3 segments, got %d", len(segments))
	}
}

func TestSplitReplySegmentsBlankLineByDefault(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.EnableSpaceSegmentDelimiter
	cfg.EnableSpaceSegmentDelimiter = false
	defer func() { cfg.EnableSpaceSegmentDelimiter = previous }()

	segments := splitReplySegments("第一段\n\n第二段\r\n\r\n第三段")
	if len(segments) != 3 {
		t.Fatalf("expected 3 segments, got %d: %#v", len(segments), segments)
	}
	if segments[0] != "第一段" || segments[1] != "第二段" || segments[2] != "第三段" {
		t.Fatalf("unexpected segments: %#v", segments)
	}
}

func TestSplitReplySegmentsNewlines(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.EnableSpaceSegmentDelimiter
	cfg.EnableSpaceSegmentDelimiter = false
	defer func() { cfg.EnableSpaceSegmentDelimiter = previous }()

	for _, text := range []string{
		"第一行\n第二行",
		"第一行\r\n第二行",
		"第一行\r第二行",
		" \n第一行\n \t\n第二行\n ",
		"第一行$\n第二行",
	} {
		t.Run(text, func(t *testing.T) {
			segments := splitReplySegments(text)
			if len(segments) != 2 || segments[0] != "第一行" || segments[1] != "第二行" {
				t.Fatalf("expected two non-empty lines, got %#v", segments)
			}
		})
	}
}

func TestParseOutboundMessagesSplitsLoggedNewlineReply(t *testing.T) {
	var entry struct {
		Reply string `json:"reply"`
	}
	if err := json.Unmarshal([]byte(`{"reply":"嗯，时间过得也太快了点\n我这段时间基本没变化，还是在熬夜刷番\n你呢，课业和社团现在哪边更折腾"}`), &entry); err != nil {
		t.Fatal(err)
	}
	want := []string{"嗯，时间过得也太快了点", "我这段时间基本没变化，还是在熬夜刷番", "你呢，课业和社团现在哪边更折腾"}
	items := ParseOutboundMessages(entry.Reply)
	if len(items) != len(want) {
		t.Fatalf("expected %d outbound messages, got %#v", len(want), items)
	}
	for i, item := range items {
		if item.Index != i || item.Kind != "text" || item.Content != want[i] || item.OneBotText != want[i] {
			t.Fatalf("unexpected outbound message %d: %#v", i, item)
		}
	}
}

func TestSplitReplySegmentsSupportsDollarAndBlankLineTogether(t *testing.T) {
	segments := splitReplySegments("第一段$第二段\n\n第三段")
	if len(segments) != 3 {
		t.Fatalf("expected 3 segments, got %d: %#v", len(segments), segments)
	}
}

func TestSplitReplySegmentsDoesNotUseSpaceByDefault(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.EnableSpaceSegmentDelimiter
	cfg.EnableSpaceSegmentDelimiter = false
	defer func() {
		cfg.EnableSpaceSegmentDelimiter = previous
	}()

	segments := splitReplySegments("第一句 第二句 第三句")
	if len(segments) != 1 {
		t.Fatalf("expected 1 segment when space delimiter disabled, got %d", len(segments))
	}
}

func TestSplitReplySegmentsUsesSpaceWhenEnabled(t *testing.T) {
	cfg := config.GetConfig()
	previous := cfg.EnableSpaceSegmentDelimiter
	cfg.EnableSpaceSegmentDelimiter = true
	defer func() {
		cfg.EnableSpaceSegmentDelimiter = previous
	}()

	segments := splitReplySegments("第一句 第二句 第三句")
	if len(segments) != 3 {
		t.Fatalf("expected 3 segments when space delimiter enabled, got %d", len(segments))
	}
}
