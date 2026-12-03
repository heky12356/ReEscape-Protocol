package service

import (
	"encoding/json"
	"testing"
)

func TestParseOutboundMessagesExpandsTextImagesAndKeepsDelimiterText(t *testing.T) {
	items := ParseOutboundMessages("给你这张[[image:hamster_glasses]]晚安$早点睡")
	if len(items) != 3 {
		t.Fatalf("expected 3 outbound items, got %d", len(items))
	}
	if items[0].Kind != "text" || items[0].Content != "给你这张" {
		t.Fatalf("unexpected first item: %#v", items[0])
	}
	if items[1].Kind != "image" || items[1].AssetID != "hamster_glasses" {
		t.Fatalf("unexpected image item: %#v", items[1])
	}
	if items[2].Content != "晚安$早点睡" {
		t.Fatalf("unexpected text after image: %#v", items[2])
	}
}

func TestParseMessageIDAcceptsNumberAndString(t *testing.T) {
	for _, raw := range []string{`{"message_id":123}`, `{"message_id":"456"}`} {
		if got := parseMessageID(json.RawMessage(raw)); got == 0 {
			t.Fatalf("expected message id from %s", raw)
		}
	}
}

func TestSplitReplySegmentsKeepsDollarLiteral(t *testing.T) {
	segments := splitReplySegments("第一句$第二句$第三句")
	if len(segments) != 1 || segments[0] != "第一句$第二句$第三句" {
		t.Fatalf("unexpected segments: %#v", segments)
	}
}

func TestSplitReplySegmentsKeepsBlankLinesLiteral(t *testing.T) {
	segments := splitReplySegments("第一段\n\n第二段\r\n\r\n第三段")
	if len(segments) != 1 || segments[0] != "第一段\n\n第二段\r\n\r\n第三段" {
		t.Fatalf("unexpected segments: %#v", segments)
	}
}

func TestParseOutboundMessagesKeepsLoggedNewlineReply(t *testing.T) {
	var entry struct {
		Reply string `json:"reply"`
	}
	if err := json.Unmarshal([]byte(`{"reply":"嗯，时间过得也太快了点\n我这段时间基本没变化，还是在熬夜刷番\n你呢，课业和社团现在哪边更折腾"}`), &entry); err != nil {
		t.Fatal(err)
	}
	want := "嗯，时间过得也太快了点\n我这段时间基本没变化，还是在熬夜刷番\n你呢，课业和社团现在哪边更折腾"
	items := ParseOutboundMessages(entry.Reply)
	if len(items) != 1 || items[0].Content != want || items[0].OneBotText != want {
		t.Fatalf("expected one literal outbound message, got %#v", items)
	}
}

func TestSplitReplySegmentsUsesExplicitMarkerOutsideCodeFence(t *testing.T) {
	segments := splitReplySegments("第一段$原样\n<SEG>\n```text\n<SEG>\n```\n<SEG>\n最后一段")
	if len(segments) != 3 {
		t.Fatalf("expected 3 segments, got %d: %#v", len(segments), segments)
	}
	if segments[0] != "第一段$原样" || segments[1] != "```text\n<SEG>\n```" || segments[2] != "最后一段" {
		t.Fatalf("unexpected segments: %#v", segments)
	}
}

func TestSplitReplySegmentsDoesNotUseSpaceAsDelimiter(t *testing.T) {
	segments := splitReplySegments("第一句 第二句 第三句")
	if len(segments) != 1 || segments[0] != "第一句 第二句 第三句" {
		t.Fatalf("expected space to remain literal, got %#v", segments)
	}
}

func TestParseStructuredOutboundMessagesPreservesTextAndMetadata(t *testing.T) {
	items := ParseStructuredOutboundMessages([]DeliverySegment{
		{Text: "第一段\n保留换行 $PATH", Mentions: []int64{42}},
		{Text: "第二段"},
	}, 9001)
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %#v", items)
	}
	if items[0].Content != "第一段\n保留换行 $PATH" || items[0].ReplyTo != 9001 || len(items[0].Mentions) != 1 || items[0].Mentions[0] != 42 {
		t.Fatalf("unexpected first structured item: %#v", items[0])
	}
	if items[1].Content != "第二段" || items[1].ReplyTo != 0 {
		t.Fatalf("reply target leaked to later segment: %#v", items[1])
	}
}

func TestParseStructuredOutboundMessagesPreservesCodeIndentation(t *testing.T) {
	text := "```go\n\tfmt.Println(\"hello\")\n```\n"
	items := ParseStructuredOutboundMessages([]DeliverySegment{{Text: text}}, 0)
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %#v", items)
	}
	if items[0].Content != text || items[0].OneBotText != text {
		t.Fatalf("structured text was normalized: %#v", items[0])
	}
}
