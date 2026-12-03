package agent

import (
	"strings"
	"testing"

	openai "github.com/sashabaranov/go-openai"
)

func TestParseSubmittedChatReplyPreservesTextAndMetadata(t *testing.T) {
	reply, err := parseSubmittedChatReply(openai.ToolCall{
		Function: openai.FunctionCall{
			Name: SubmitChatReplyToolName,
			Arguments: `{
				"reply_to_message_id":249,
				"segments":[
					{"text":"6$乐\n公式 $x+y$","mentions":[42,42,0]},
					{"text":"第二段"}
				]
			}`,
		},
	})
	if err == nil {
		t.Fatal("invalid mention should be rejected")
	}

	reply, err = parseSubmittedChatReply(openai.ToolCall{
		Function: openai.FunctionCall{
			Name: SubmitChatReplyToolName,
			Arguments: `{
				"reply_to_message_id":249,
				"segments":[
					{"text":"6$乐\n公式 $x+y$","mentions":[42,42]},
					{"text":"第二段"}
				]
			}`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reply.Structured || reply.ReplyToMessageID != 249 || len(reply.Segments) != 2 {
		t.Fatalf("unexpected final reply: %+v", reply)
	}
	if reply.Segments[0].Text != "6$乐\n公式 $x+y$" || len(reply.Segments[0].Mentions) != 1 || reply.Segments[0].Mentions[0] != 42 {
		t.Fatalf("text or mention was not preserved: %+v", reply.Segments[0])
	}
	if reply.Content != "6$乐\n公式 $x+y$\n第二段" {
		t.Fatalf("transcript content changed: %q", reply.Content)
	}
}

func TestFinalReplyFromToolCallsRejectsMixedToolCalls(t *testing.T) {
	reply, matched, err := finalReplyFromToolCalls([]openai.ToolCall{
		{Function: openai.FunctionCall{Name: SubmitChatReplyToolName, Arguments: `{"segments":[{"text":"好"}]}`}},
		{Function: openai.FunctionCall{Name: "get_memory_context", Arguments: `{}`}},
	})
	if !matched || err == nil || reply.Content != "" || !strings.Contains(err.Error(), "only tool call") {
		t.Fatalf("mixed final reply was accepted: reply=%+v matched=%v err=%v", reply, matched, err)
	}
}

func TestSubmittedChatReplyPreservesIndentationAndRejectsTrailingData(t *testing.T) {
	reply, err := parseSubmittedChatReply(openai.ToolCall{Function: openai.FunctionCall{
		Arguments: `{"segments":[{"text":"    echo hello\n    echo next\n"}]}`,
	}})
	if err != nil || len(reply.Segments) != 1 || reply.Segments[0].Text != "    echo hello\n    echo next\n" {
		t.Fatalf("code whitespace changed: %+v %v", reply, err)
	}
	for _, arguments := range []string{
		`{"segments":[{"text":"valid"}]} trailing text`,
		`{"segments":[{"text":"valid"}]} {"segments":[{"text":"lost"}]}`,
		`{"segments":[{"text":"valid","unexpected":true}]}`,
		`{"segments":[{"text":"valid"}]}</think>`,
		`{"segments":[{"text":"valid"}]}<｜DSML｜calls>incomplete`,
		`{"segments":[{"text":"valid"}]}<｜DSML｜calls></｜DSML｜calls> trailing text`,
	} {
		if _, err := parseSubmittedChatReply(openai.ToolCall{Function: openai.FunctionCall{Arguments: arguments}}); err == nil {
			t.Fatalf("accepted malformed submission: %s", arguments)
		}
	}
}

func TestSubmittedChatReplyAcceptsDeepSeekProtocolTrailer(t *testing.T) {
	// Reproduces the gateway response shape from msg-610 with neutral text.
	const envelope = `<｜DSML｜calls><｜DSML｜invokename="submit_chat_reply"><｜DSML｜parametername="segments"string="false">[{"text":"duplicate payload must be ignored"}]</｜DSML｜parameter></｜DSML｜invoke></｜DSML｜calls>`
	for _, prefix := range []string{"", "</think>", "</think>\n"} {
		reply, err := parseSubmittedChatReply(openai.ToolCall{Function: openai.FunctionCall{
			Arguments: `{"segments":[{"text":"第一段\n保留换行"},{"text":"第二段"}]}` + prefix + envelope,
		}})
		if err != nil || len(reply.Segments) != 2 || reply.Segments[0].Text != "第一段\n保留换行" || reply.Segments[1].Text != "第二段" {
			t.Fatalf("protocol trailer rejected or leaked into reply: %+v %v", reply, err)
		}
	}
	reply, err := parseSubmittedChatReply(openai.ToolCall{Function: openai.FunctionCall{
		Arguments: `{"segments":[{"text":"literal </think><｜DSML｜calls> example"}]}`,
	}})
	if err != nil || reply.Content != "literal </think><｜DSML｜calls> example" {
		t.Fatalf("protocol markers inside text changed: %+v %v", reply, err)
	}
}
