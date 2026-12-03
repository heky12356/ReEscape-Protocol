package service

import (
	"reflect"
	"testing"
)

func TestSplitFallbackReplyUsesChatBoundariesAndPreservesFormatting(t *testing.T) {
	for _, test := range []struct {
		name string
		text string
		want []string
	}{
		{name: "empty", text: " \n "},
		{name: "chat lines", text: "好嘛，我记住了\n以后一句一句说\n你呢，还在看项目吗", want: []string{"好嘛，我记住了", "以后一句一句说", "你呢，还在看项目吗"}},
		{name: "sentences", text: "今天看完了。你呢？要不要继续聊！", want: []string{"今天看完了。", "你呢？", "要不要继续聊！"}},
		{name: "closing quotes", text: "He said \"Hi!\" Next?", want: []string{"He said \"Hi!\"", "Next?"}},
		{name: "decimal", text: "版本是 1.25。可以试试。", want: []string{"版本是 1.25。", "可以试试。"}},
		{name: "bounded overflow", text: "一\n二\n三\n四\n五", want: []string{"一", "二", "三\n四\n五"}},
		{name: "explicit boundaries", text: "第一段\n<SEG>\n第二段\n保留段内换行", want: []string{"第一段", "第二段\n保留段内换行"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SplitFallbackReply(test.text); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("segments = %#v, want %#v", got, test.want)
			}
		})
	}
	for _, text := range []string{
		"    echo hello!\n    echo next\n",
		"{\n  \"a\": 1,\n  \"b\": 2\n}\n",
		"示例：\n```go\n\tfmt.Println(\"hello!\")\n```\n原样发送。",
		"保留 `echo hello!`。\n不要拆命令。",
		"公式 $x+y$。\n价格是 $6。",
		"看看 https://example.com/a?x=1.25\n链接别拆开。",
		"步骤：\n1. 打开项目。\n2. 执行命令。",
		"列表：\n- 第一项。\n- 第二项。",
		"> 引用第一句。\n> 引用第二句。",
		"| 名称 | 数量 |\n| --- | --- |\n| 项目 | 2 |",
		"给你这张[[image:hamster_glasses]]\n晚安。",
	} {
		if got := SplitFallbackReply(text); len(got) != 1 || got[0] != text {
			t.Fatalf("formatted reply changed: %#v, want %q", got, text)
		}
	}
}
