package handler

import (
	"time"

	"project-yume/internal/llmcontent"
	"project-yume/internal/model"
	"project-yume/internal/service"

	"github.com/sashabaranov/go-openai"
)

// MessageContext is the normalized input shared by the inbound pipeline and ReAct runtime.
type MessageContext struct {
	RequestID                  string
	SessionID                  string
	UserID                     int64
	GroupID                    int64
	ChatType                   int
	MessageID                  int64
	UserRevision               uint64
	MessageIDs                 []int64
	RawSegments                []string
	RawSegmentTimes            []int64
	Parts                      []model.MessagePart
	Aggregated                 bool
	SegmentCount               int
	RawMessage                 string
	Message                    string
	ReceivedAt                 time.Time
	StartedAt                  time.Time
	EndedAt                    time.Time
	PreviousUserMessageAt      time.Time
	PreviousAssistantMessageAt time.Time
	PreviousInteractionAt      time.Time
	DropReason                 string
}

// ProcessResult is the normalized outcome of a ReAct turn.
type ProcessResult struct {
	Handled         bool
	Replied         bool
	MemoryManaged   bool
	ScheduleManaged bool
	Emotion         string
	Intention       string
	ReplyMode       service.ReplyMode
	Reply           string
}

func BuildConversationUserMessage(ctx MessageContext) (openai.ChatCompletionMessage, bool) {
	return llmcontent.UserMessage(ctx.Message, ctx.Parts)
}
