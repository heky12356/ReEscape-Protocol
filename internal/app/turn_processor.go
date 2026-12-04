package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"project-yume/internal/agent"
	"project-yume/internal/config"
	"project-yume/internal/domain/intent"
	"project-yume/internal/eventlog"
	"project-yume/internal/handler"
	"project-yume/internal/inbound"
	"project-yume/internal/memory"
	"project-yume/internal/metrics"
	"project-yume/internal/model"
	"project-yume/internal/scheduler"
	"project-yume/internal/service"
	"project-yume/internal/state"
	"project-yume/internal/utils"

	"github.com/gorilla/websocket"
	"github.com/sashabaranov/go-openai"
)

func startAgentMessageProcessor(c *websocket.Conn, msgChan chan model.Msg,
	pipeline *inbound.Pipeline, agentRuntime *agent.RuntimeHandle, eventStore eventlog.Store,
	naturalScheduler *scheduler.NaturalScheduler, ctx context.Context,
) {
	var workers sync.WaitGroup
	defer workers.Wait()

	for {
		select {
		case <-ctx.Done():
			utils.Info("消息处理器已停止")
			return
		case msg, ok := <-msgChan:
			if !ok {
				utils.Info("消息通道已关闭")
				return
			}

			sessionID := state.BuildSessionID(msg.User_id, msg.Group_id, msg.Type)
			enrichedParts := service.EnrichMessageParts(c, msg.Parts)
			if len(enrichedParts) == 0 {
				enrichedParts = append([]model.MessagePart(nil), msg.Parts...)
			}
			startedAt := time.Unix(msg.Time, 0)
			if msg.StartTime != 0 {
				startedAt = time.Unix(msg.StartTime, 0)
			}
			endedAt := time.Unix(msg.Time, 0)
			if msg.EndTime != 0 {
				endedAt = time.Unix(msg.EndTime, 0)
			}
			messageIDs := msg.MessageIDs
			if len(messageIDs) == 0 && msg.MessageID != 0 {
				messageIDs = []int64{msg.MessageID}
			}
			rawSegments := msg.RawSegments
			if len(rawSegments) == 0 && msg.Message != "" {
				rawSegments = []string{msg.Message}
			}
			rawSegmentTimes := msg.RawSegmentTimes
			if len(rawSegmentTimes) == 0 && msg.Time != 0 {
				rawSegmentTimes = []int64{msg.Time}
			}
			messageCtx := handler.MessageContext{
				RequestID:       buildMessageRequestID(msg.MessageID),
				SessionID:       sessionID,
				UserID:          msg.User_id,
				GroupID:         msg.Group_id,
				ChatType:        msg.Type,
				MessageID:       msg.MessageID,
				UserRevision:    msg.UserRevision,
				MessageIDs:      messageIDs,
				RawSegments:     rawSegments,
				RawSegmentTimes: rawSegmentTimes,
				Parts:           enrichedParts,
				Aggregated:      msg.Aggregated,
				SegmentCount:    len(rawSegments),
				RawMessage:      msg.Message,
				ReceivedAt:      endedAt,
				StartedAt:       startedAt,
				EndedAt:         endedAt,
			}

			if err := pipeline.Run(&messageCtx); err != nil {
				var skipErr *inbound.SkipError
				if errors.As(err, &skipErr) {
					clearPendingUserTurnIfMarked(sessionID, msg.UserRevision)
					utils.Infow("message skipped",
						utils.String("request_id", messageCtx.RequestID),
						utils.String("session_id", sessionID),
						utils.Int64("user_id", msg.User_id),
						utils.Int64("group_id", msg.Group_id),
						utils.Int64("message_id", msg.MessageID),
						utils.Bool("aggregated", messageCtx.Aggregated),
						utils.Int("segment_count", messageCtx.SegmentCount),
						utils.String("reason", messageCtx.DropReason),
					)
					metrics.IncCounter(
						"bot_ws_messages_total",
						"Total WebSocket messages by lifecycle result.",
						map[string]string{"result": "skipped"},
					)
					if msg.Message == "exit();" && messageCtx.DropReason == "filter: control command" {
						utils.Info("收到退出命令")
						return
					}
					continue
				}
				clearPendingUserTurnIfMarked(sessionID, msg.UserRevision)
				utils.Errorw("message pipeline failed",
					utils.String("request_id", messageCtx.RequestID),
					utils.String("session_id", sessionID),
					utils.Int64("user_id", msg.User_id),
					utils.Int64("group_id", msg.Group_id),
					utils.Int64("message_id", msg.MessageID),
					utils.Err(err),
				)
				metrics.IncCounter(
					"bot_ws_messages_total",
					"Total WebSocket messages by lifecycle result.",
					map[string]string{"result": "pipeline_error"},
				)
				continue
			}

			if err := admitAgentMessage(ctx, msg, &messageCtx, eventStore, naturalScheduler); err != nil {
				clearPendingUserTurnIfMarked(sessionID, messageCtx.UserRevision)
				utils.Error("persist incoming conversation failed: %v", err)
				continue
			}
			workers.Add(1)
			go func(message model.Msg, admitted handler.MessageContext) {
				defer workers.Done()
				runAdmittedAgentMessage(ctx, c, message, admitted, agentRuntime, eventStore, naturalScheduler)
			}(msg, messageCtx)
		}
	}
}

// admitAgentMessage applies durable conversation admission in receive order.
// Generation runs concurrently across sessions; revision gates ensure that an
// older turn can never publish after a newer message has superseded it.
func admitAgentMessage(ctx context.Context, msg model.Msg, messageCtx *handler.MessageContext,
	eventStore eventlog.Store, naturalScheduler *scheduler.NaturalScheduler,
) error {
	sessionID := messageCtx.SessionID
	state.GetManager().EnsureSession(sessionID, msg.User_id, msg.Group_id, msg.Type)
	messageCtx.UserRevision = state.GetManager().BeginUserTurnRevision(sessionID, msg.UserRevision, messageCtx.StartedAt)
	appendTurnGateEvent(ctx, eventStore, "user_turn_started", sessionID, msg.User_id, map[string]any{
		"request_id": messageCtx.RequestID,
		"message_id": msg.MessageID,
	})
	timing := state.GetManager().GetTimingSnapshot(sessionID)
	messageCtx.PreviousUserMessageAt = timing.LastUserMessageAt
	messageCtx.PreviousAssistantMessageAt = timing.LastAssistantMessageAt
	messageCtx.PreviousInteractionAt = timing.LastInteractionAt
	previousConversation := state.GetManager().GetConversation(sessionID)
	recordIncomingConversationTurn(*messageCtx)
	service.IngestUserMemory(msg.User_id, sessionID, messageCtx.Message, previousConversation)
	if naturalScheduler != nil && !state.GetManager().GetProactiveSchedule(sessionID).Manual {
		naturalScheduler.RescheduleFrom(sessionID, messageCtx.EndedAt)
	}
	return state.GetManager().Flush()
}

func runAdmittedAgentMessage(ctx context.Context, c *websocket.Conn, msg model.Msg,
	messageCtx handler.MessageContext, agentRuntime *agent.RuntimeHandle, eventStore eventlog.Store,
	naturalScheduler *scheduler.NaturalScheduler,
) {
	cfg := config.GetConfig()
	sessionID := messageCtx.SessionID
	userTurnEnded := false
	endUserTurn := func() {
		if userTurnEnded {
			return
		}
		state.GetManager().EndUserTurnRevision(sessionID, messageCtx.UserRevision, time.Now())
		userTurnEnded = true
	}
	defer func() {
		endUserTurn()
		if err := state.GetManager().Flush(); err != nil {
			utils.Error("persist completed conversation failed: %v", err)
		}
	}()

	utils.Infow("message processing started",
		utils.String("request_id", messageCtx.RequestID),
		utils.String("session_id", sessionID),
		utils.Int64("user_id", msg.User_id),
		utils.Int64("group_id", msg.Group_id),
		utils.Int64("message_id", msg.MessageID),
		utils.Bool("aggregated", messageCtx.Aggregated),
		utils.Int("segment_count", messageCtx.SegmentCount),
		utils.String("message", messageCtx.Message),
		utils.Int("state", int(state.GetManager().GetState(sessionID))),
	)

	result, err := processMessageTurn(ctx, c, messageCtx, agentRuntime, eventStore)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			appendTurnGateEvent(ctx, eventStore, "user_turn_superseded", sessionID, msg.User_id, map[string]any{
				"request_id": messageCtx.RequestID,
				"revision":   messageCtx.UserRevision,
			})
			return
		}
		utils.Errorw("agent turn processing failed",
			utils.String("request_id", messageCtx.RequestID),
			utils.String("session_id", sessionID),
			utils.Int64("user_id", msg.User_id),
			utils.Int64("group_id", msg.Group_id),
			utils.Int64("message_id", msg.MessageID),
			utils.Err(err),
		)
		metrics.IncCounter(
			"bot_ws_messages_total",
			"Total WebSocket messages by lifecycle result.",
			map[string]string{"result": "agent_error"},
		)
		appendTurnGateEvent(ctx, eventStore, "user_turn_completed", sessionID, msg.User_id, map[string]any{
			"request_id": messageCtx.RequestID,
			"result":     "agent_error",
		})
		return
	}

	if result.Replied {
		recordedAt := time.Now()
		recordAssistantConversationTurn(sessionID, result.Reply, false, recordedAt)
		if cfg.EnableEmotionalMemory {
			memory.GetManager().RecordInteraction(msg.User_id, messageCtx.Message, result.Reply, result.Emotion, result.Intention)
		}
		if naturalScheduler != nil && !result.ScheduleManaged {
			naturalScheduler.RescheduleFrom(sessionID, recordedAt)
		}
	}
	if result.ReplyMode != "" {
		state.GetManager().UpdateLastReplyMode(sessionID, string(result.ReplyMode))
	}

	utils.Infow("message processing completed",
		utils.String("request_id", messageCtx.RequestID),
		utils.String("session_id", sessionID),
		utils.Int64("user_id", msg.User_id),
		utils.Int64("group_id", msg.Group_id),
		utils.Int64("message_id", msg.MessageID),
		utils.Bool("aggregated", messageCtx.Aggregated),
		utils.Int("segment_count", messageCtx.SegmentCount),
		utils.Bool("handled", result.Handled),
		utils.Bool("replied", result.Replied),
		utils.String("reply_mode", string(result.ReplyMode)),
		utils.String("emotion", result.Emotion),
		utils.String("intention", result.Intention),
		utils.String("reply", result.Reply),
		utils.Int("state", int(state.GetManager().GetState(sessionID))),
	)
	metrics.IncCounter(
		"bot_ws_messages_total",
		"Total WebSocket messages by lifecycle result.",
		map[string]string{"result": "processed"},
	)
	appendTurnGateEvent(ctx, eventStore, "user_turn_completed", sessionID, msg.User_id, map[string]any{
		"request_id": messageCtx.RequestID,
		"result":     "processed",
		"replied":    result.Replied,
	})
}

func processMessageTurn(ctx context.Context, c *websocket.Conn, messageCtx handler.MessageContext,
	agentRuntime *agent.RuntimeHandle, eventStore eventlog.Store,
) (*handler.ProcessResult, error) {
	cfg := config.GetConfig()
	if !cfg.EnableReactAgent {
		return nil, fmt.Errorf("ReAct agent is disabled; no message runtime is configured")
	}
	if agentRuntime == nil {
		return nil, fmt.Errorf("ReAct runtime handle is unavailable")
	}
	runtime := agentRuntime.Get()
	if runtime == nil {
		return nil, fmt.Errorf("ReAct runtime is unavailable")
	}
	turnCtx, finish := state.GetManager().BeginUserReply(ctx, messageCtx.SessionID, messageCtx.UserRevision)
	defer finish()
	if err := turnCtx.Err(); err != nil {
		return nil, err
	}

	history, checkpoint := state.GetManager().WorkingHistory(messageCtx.SessionID)
	turn := agent.NewTurnContext(agent.TurnInput{
		RequestID:                  messageCtx.RequestID,
		SessionID:                  messageCtx.SessionID,
		UserID:                     messageCtx.UserID,
		GroupID:                    messageCtx.GroupID,
		ChatType:                   messageCtx.ChatType,
		Message:                    messageCtx.Message,
		Parts:                      messageCtx.Parts,
		ReferenceTime:              messageCtx.ReceivedAt,
		StartedAt:                  messageCtx.StartedAt,
		EndedAt:                    messageCtx.EndedAt,
		Aggregated:                 messageCtx.Aggregated,
		SegmentCount:               messageCtx.SegmentCount,
		RawSegments:                messageCtx.RawSegments,
		RawSegmentTimes:            messageCtx.RawSegmentTimes,
		PreviousUserMessageAt:      messageCtx.PreviousUserMessageAt,
		PreviousAssistantMessageAt: messageCtx.PreviousAssistantMessageAt,
		PreviousInteractionAt:      messageCtx.PreviousInteractionAt,
		Trigger:                    agent.TriggerMessage,
		Actor:                      agent.ActorUser,
		HistorySnapshot:            history,
		WorkingContextSnapshot:     &checkpoint,
	})
	if messageCtx.GroupID == 0 {
		runtime.ScheduleContextCompaction(turn)
	}

	agentResult, err := runtime.RunTurn(turnCtx, turn)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			// Preserve facts from tools that finished before supersession.
			if eventStore != nil && len(agentResult.Events) > 0 {
				if appendErr := eventStore.Append(context.WithoutCancel(ctx), agentResult.Events...); appendErr != nil {
					utils.Warn("append superseded agent events failed: %v", appendErr)
				}
			}
			return nil, err
		}
		if eventStore != nil {
			if len(agentResult.Events) > 0 {
				if appendErr := eventStore.Append(context.WithoutCancel(ctx), agentResult.Events...); appendErr != nil {
					utils.Warn("append agent failure details failed: %v", appendErr)
				}
			}
			appendErr := eventStore.Append(context.WithoutCancel(ctx), eventlog.Event{
				Type: "agent_turn_failed", RequestID: messageCtx.RequestID, TurnID: messageCtx.RequestID,
				SessionID: messageCtx.SessionID, UserID: messageCtx.UserID,
				Actor: "runtime", Message: err.Error(), CreatedAt: time.Now(),
			})
			if appendErr != nil {
				utils.Warn("append agent failure event failed: %v", appendErr)
			}
		}
		return nil, fmt.Errorf("ReAct turn failed: %w", err)
	}

	reply := strings.TrimSpace(agentResult.FinalReply.Content)
	if agentResult.ShouldSend && reply != "" {
		request := deliveryRequestFromFinalReply(service.DeliveryRequest{
			TurnID: messageCtx.RequestID, SourceTurnID: messageCtx.RequestID,
			SessionID: messageCtx.SessionID, UserID: messageCtx.UserID,
			UserRevision: messageCtx.UserRevision,
		}, agentResult.FinalReply)
		delivery := service.DeliverTurnReply(turnCtx, c, request)
		agentResult.Events = append(agentResult.Events, deliveryEvents(delivery, messageCtx.UserID)...)
		if delivery.Status != service.DeliveryResultDelivered && delivery.Status != service.DeliveryResultPartial {
			if eventStore != nil {
				if appendErr := eventStore.Append(context.WithoutCancel(ctx), agentResult.Events...); appendErr != nil {
					utils.Warn("append agent events failed: %v", appendErr)
				}
			}
			return &handler.ProcessResult{Handled: agentResult.Handled, MemoryManaged: true, ScheduleManaged: agentResult.ScheduleManaged, ReplyMode: service.ReplyModeFullReply}, nil
		}
		agentResult.FinalReply.Content = delivery.DeliveredContent
		reply = delivery.DeliveredContent
		memory.GetStyleManager().RecordUsage(cfg.Character, messageCtx.UserID, messageCtx.SessionID, service.BuildAssistantTranscript(reply), turn.UsedStyleIDs())
	}
	if eventStore != nil {
		if appendErr := eventStore.Append(context.WithoutCancel(ctx), agentResult.Events...); appendErr != nil {
			utils.Warn("append agent events failed: %v", appendErr)
		}
	}
	return &handler.ProcessResult{
		Handled:         agentResult.Handled,
		Replied:         agentResult.ShouldSend && reply != "",
		MemoryManaged:   true,
		ScheduleManaged: agentResult.ScheduleManaged,
		ReplyMode:       service.ReplyModeFullReply,
		Reply:           service.BuildAssistantTranscript(reply),
	}, nil
}

func deliveryEvents(result service.DeliveryResult, userID int64) []eventlog.Event {
	events := make([]eventlog.Event, 0, len(result.Items)+2)
	events = append(events, eventlog.Event{Type: "delivery_started", RequestID: result.TurnID, TurnID: result.TurnID, DeliveryID: result.DeliveryID, IntentID: result.IntentID, SessionID: result.SessionID, UserID: userID, Actor: "runtime", CreatedAt: result.StartedAt, Data: map[string]any{
		"open_loop_id": result.OpenLoopID, "item_count": len(result.Items),
	}})
	for _, item := range result.Items {
		createdAt := item.DeliveredAt
		if createdAt.IsZero() {
			createdAt = item.StartedAt
		}
		if createdAt.IsZero() {
			createdAt = result.FinishedAt
		}
		events = append(events, eventlog.Event{Type: "delivery_item_" + string(item.Status), RequestID: result.TurnID, TurnID: result.TurnID, DeliveryID: result.DeliveryID, IntentID: result.IntentID, SessionID: result.SessionID, UserID: userID, Actor: "runtime", CreatedAt: createdAt, Data: map[string]any{
			"open_loop_id": result.OpenLoopID, "item_index": item.Index, "kind": item.Kind, "status": string(item.Status), "message_id": item.MessageID, "reply_to": item.ReplyTo, "mentions": item.Mentions, "asset_id": item.AssetID, "error": item.Error,
		}})
	}
	typ := "reply_delivery_failed"
	if result.Status == service.DeliveryResultDelivered {
		typ = "reply_delivered"
	}
	if result.Status == service.DeliveryResultPartial {
		typ = "reply_partial"
	}
	if result.Status == service.DeliveryResultCancelled {
		typ = "reply_cancelled"
	}
	events = append(events, eventlog.Event{Type: typ, RequestID: result.TurnID, TurnID: result.TurnID, DeliveryID: result.DeliveryID, IntentID: result.IntentID, SessionID: result.SessionID, UserID: userID, Actor: "runtime", Message: result.DeliveredContent, CreatedAt: result.FinishedAt, Data: map[string]any{
		"open_loop_id": result.OpenLoopID, "status": result.Status, "first_committed": result.FirstCommitted, "delivered_count": result.DeliveredCount, "failed_count": result.FailedCount, "cancelled_count": result.CancelledCount, "error": result.Error,
	}})
	if result.IntentID != "" {
		intentEvent := "intent_delivery_completed"
		switch result.Status {
		case service.DeliveryResultPartial, service.DeliveryResultFailed, service.DeliveryResultCancelled:
			intentEvent = "intent_delivery_deferred"
		}
		if item, ok := state.GetManager().GetIntent(result.IntentID); ok && item.Status == intent.StatusPaused {
			intentEvent = "intent_delivery_retry_exhausted"
		}
		events = append(events, eventlog.Event{Type: intentEvent, RequestID: result.TurnID, TurnID: result.TurnID, DeliveryID: result.DeliveryID, IntentID: result.IntentID, SessionID: result.SessionID, UserID: userID, Actor: "runtime", CreatedAt: result.FinishedAt, Data: map[string]any{
			"status": result.Status, "retryable": result.Retryable, "error": result.Error,
		}})
	}
	return events
}

func recordIncomingConversationTurn(messageCtx handler.MessageContext) {
	if userMessage, ok := handler.BuildConversationUserMessage(messageCtx); ok {
		state.GetManager().RecordUserTurn(messageCtx.SessionID, userMessage, messageCtx.EndedAt)
		return
	}

	state.GetManager().RecordUserTurn(messageCtx.SessionID, openai.ChatCompletionMessage{
		Role:    "user",
		Content: messageCtx.Message,
	}, messageCtx.EndedAt)
}

func recordAssistantConversationTurn(sessionID, reply string, proactive bool, recordedAt time.Time) {
	trimmed := strings.TrimSpace(service.BuildAssistantTranscript(reply))
	if trimmed == "" {
		return
	}
	state.GetManager().RecordAssistantTurn(sessionID, trimmed, recordedAt, proactive)
}

func clearPendingUserTurnIfMarked(sessionID string, revision uint64) {
	if revision != 0 {
		state.GetManager().EndUserTurnRevision(sessionID, revision, time.Now())
	}
}

func appendTurnGateEvent(ctx context.Context, store eventlog.Store, eventType string, sessionID string, userID int64, data map[string]any) {
	if store == nil {
		return
	}
	if err := store.Append(context.WithoutCancel(ctx), eventlog.Event{
		Type:      eventType,
		SessionID: sessionID,
		UserID:    userID,
		Actor:     "runtime",
		Data:      data,
		CreatedAt: time.Now(),
	}); err != nil {
		utils.Warn("append turn gate event failed: %v", err)
	}
}

func buildMessageRequestID(messageID int64) string {
	if messageID != 0 {
		return fmt.Sprintf("msg-%d", messageID)
	}
	return utils.NewRequestID("msg")
}
