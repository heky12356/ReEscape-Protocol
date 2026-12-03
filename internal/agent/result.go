package agent

import "project-yume/internal/eventlog"

type ReplySegment struct {
	Text     string  `json:"text"`
	Mentions []int64 `json:"mentions,omitempty"`
}

type FinalReply struct {
	Content          string         `json:"content"`
	Segments         []ReplySegment `json:"segments,omitempty"`
	ReplyToMessageID int64          `json:"reply_to_message_id,omitempty"`
	Structured       bool           `json:"structured,omitempty"`
	FallbackReason   string         `json:"fallback_reason,omitempty"`
}

type TurnResult struct {
	Handled         bool             `json:"handled"`
	ShouldSend      bool             `json:"should_send"`
	FinalReply      FinalReply       `json:"final_reply"`
	ScheduleManaged bool             `json:"schedule_managed"`
	Trace           Trace            `json:"trace"`
	Events          []eventlog.Event `json:"events"`
}
