package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"project-yume/internal/assets"
	"project-yume/internal/connect"
	"project-yume/internal/domain/intent"
	"project-yume/internal/eventlog"
	"project-yume/internal/metrics"
	"project-yume/internal/state"
	"project-yume/internal/utils"

	"github.com/gorilla/websocket"
)

type DeliveryStatus string

const (
	DeliveryPending   DeliveryStatus = "pending"
	DeliverySending   DeliveryStatus = "sending"
	DeliveryDelivered DeliveryStatus = "delivered"
	DeliveryFailed    DeliveryStatus = "failed"
	DeliveryCancelled DeliveryStatus = "cancelled"
	DeliverySkipped   DeliveryStatus = "skipped"
)

const (
	DeliveryResultEmpty     = "empty"
	DeliveryResultDelivered = "delivered"
	DeliveryResultPartial   = "partial"
	DeliveryResultFailed    = "failed"
	DeliveryResultCancelled = "cancelled"
)

type DeliveryItemResult struct {
	Content     string
	Index       int
	Kind        string
	Status      DeliveryStatus
	MessageID   int64
	ReplyTo     int64
	Mentions    []int64
	StartedAt   time.Time
	DeliveredAt time.Time
	Error       string
	AssetID     string
}

type DeliveryResult struct {
	DeliveryID     string
	TurnID         string
	SourceTurnID   string
	SessionID      string
	UserID         int64
	IntentID       string
	OpenLoopID     string
	Status         string
	FirstCommitted bool
	Items          []DeliveryItemResult
	DeliveredText  string
	// DeliveredContent is suitable for assistant history and contains [图片]
	// placeholders instead of local paths or OneBot CQ payloads.
	DeliveredContent string
	DeliveredCount   int
	FailedCount      int
	CancelledCount   int
	StartedAt        time.Time
	FinishedAt       time.Time
	Retryable        bool
	Error            string
}

type DeliveryRequest struct {
	GroupID          int64
	TurnID           string
	SourceTurnID     string
	SessionID        string
	UserID           int64
	UserRevision     uint64
	IntentID         string
	OpenLoopID       string
	Reply            string
	Segments         []DeliverySegment
	ReplyToMessageID int64
	Proactive        bool
	Cancel           <-chan struct{}
	EventStore       eventlog.Store
}

type DeliverySegment struct {
	Text     string
	Mentions []int64
}

// ApplyDeliveryToIntent records the business outcome of a delivery without
// letting the scheduler decide whether an intent is complete. A partial,
// failed, or cancelled delivery remains pending so it can be retried or
// explicitly handled later.
func ApplyDeliveryToIntent(result DeliveryResult, at time.Time) error {
	if result.IntentID == "" {
		return nil
	}
	if at.IsZero() {
		at = result.FinishedAt
	}
	if at.IsZero() {
		at = time.Now()
	}
	store := state.GetManager().IntentStore()
	item, ok := store.Get(result.IntentID)
	if !ok {
		return fmt.Errorf("intent not found: %s", result.IntentID)
	}
	if result.Status == DeliveryResultEmpty {
		return nil
	}
	item.LastDeliveryStatus = result.Status
	item.LastDeliveryError = strings.TrimSpace(result.Error)
	item.LastDeliveryAt = at
	if result.Status == DeliveryResultDelivered {
		if item.Status == intent.StatusCompleted {
			return nil
		}
		updated, err := store.Transition(item.ID, intent.StatusCompleted, at)
		if err != nil {
			return err
		}
		updated.LastDeliveryStatus = result.Status
		updated.LastDeliveryError = item.LastDeliveryError
		updated.LastDeliveryAt = at
		_, err = store.Upsert(updated)
		return err
	}
	if item.Status == intent.StatusCompleted || item.Status == intent.StatusCancelled {
		return nil
	}
	item.RetryCount++
	item.MaxRetries = item.EffectiveMaxRetries()
	if item.RetryCount >= item.MaxRetries {
		updated, err := store.Transition(item.ID, intent.StatusPaused, at)
		if err != nil {
			return err
		}
		updated.RetryCount, updated.MaxRetries = item.RetryCount, item.MaxRetries
		updated.LastDeliveryStatus, updated.LastDeliveryError, updated.LastDeliveryAt = item.LastDeliveryStatus, item.LastDeliveryError, item.LastDeliveryAt
		_, err = store.Upsert(updated)
		return err
	}
	item.DueAt = at.Add(deliveryRetryDelay(item.RetryCount))
	updated, err := store.Transition(item.ID, intent.StatusDeferred, at)
	if err != nil {
		return err
	}
	updated.DueAt = item.DueAt
	updated.RetryCount, updated.MaxRetries = item.RetryCount, item.MaxRetries
	updated.LastDeliveryStatus, updated.LastDeliveryError, updated.LastDeliveryAt = item.LastDeliveryStatus, item.LastDeliveryError, item.LastDeliveryAt
	_, err = store.Upsert(updated)
	return err
}

func deliveryRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	// Keep retries bounded so a repeatedly unavailable endpoint does not create
	// an unbounded delay while still avoiding an immediate duplicate send.
	delay := time.Minute * time.Duration(1<<(attempt-1))
	if delay > time.Hour {
		return time.Hour
	}
	return delay
}

// DeliverTurnReply wraps one delivery with session-level cancellation and
// interrupted-reply tracking. Callers that have a session should use this
// entry point instead of the compatibility SendMsg wrapper.
func DeliverTurnReply(ctx context.Context, conn *websocket.Conn, request DeliveryRequest) DeliveryResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if request.TurnID == "" {
		request.TurnID = request.SessionID
	}
	deliveryCtx, deliveryCancel, started := state.GetManager().BeginReplyDelivery(ctx, request.SessionID, request.TurnID, request.TurnID, request.UserRevision, request.Proactive)
	defer func() {
		deliveryCancel()
		if started {
			state.GetManager().EndActiveDelivery(request.SessionID, request.TurnID)
		}
	}()

	result := DeliverReply(deliveryCtx, conn, request)
	updateInterruptedReply(request, result)
	return result
}

// deliveryDelayFn is a variable so callers/tests can replace the humanized
// inter-message delay. Production defaults to the historical 1-3 seconds.
var (
	deliveryDelayFn = func() time.Duration {
		return time.Duration(rand.Intn(2000)+1000) * time.Millisecond
	}
	deliveryDelayMu sync.RWMutex
)

func setDeliveryDelayFn(fn func() time.Duration) func() {
	deliveryDelayMu.Lock()
	previous := deliveryDelayFn
	if fn != nil {
		deliveryDelayFn = fn
	}
	deliveryDelayMu.Unlock()
	return func() {
		deliveryDelayMu.Lock()
		deliveryDelayFn = previous
		deliveryDelayMu.Unlock()
	}
}

func nextDeliveryDelay() time.Duration {
	deliveryDelayMu.RLock()
	fn := deliveryDelayFn
	deliveryDelayMu.RUnlock()
	if fn == nil {
		return 0
	}
	return fn()
}

// DeliverReply sends every parsed outbound unit in order and returns a result
// even when delivery is only partially successful or is cancelled.
func DeliverReply(ctx context.Context, conn *websocket.Conn, request DeliveryRequest) DeliveryResult {
	if ctx == nil {
		ctx = context.Background()
	}
	started := time.Now()
	items := requestOutboundMessages(request)
	for i := range items {
		items[i].Index = i
	}
	result := DeliveryResult{
		DeliveryID:   request.TurnID,
		TurnID:       request.TurnID,
		SourceTurnID: request.SourceTurnID,
		SessionID:    request.SessionID,
		UserID:       request.UserID,
		IntentID:     request.IntentID,
		OpenLoopID:   request.OpenLoopID,
		Items:        make([]DeliveryItemResult, len(items)),
		StartedAt:    started,
	}
	defer func() {
		// Delivery metrics are recorded once at the aggregate boundary so a
		// partial result is visible without double-counting individual sends.
		metrics.IncCounter("bot_delivery_attempts_total", "Delivery outcomes.", map[string]string{
			"status":    result.Status,
			"proactive": strconv.FormatBool(request.Proactive),
		})
		metrics.ObserveDuration("bot_delivery_duration", "Delivery duration.", time.Since(started), map[string]string{
			"status":    result.Status,
			"proactive": strconv.FormatBool(request.Proactive),
		})
		for _, item := range result.Items {
			metrics.IncCounter("bot_delivery_items_total", "Delivery item outcomes.", map[string]string{
				"kind": item.Kind, "status": string(item.Status),
			})
		}
	}()
	for i, item := range items {
		content := item.Content
		if item.Kind == "image" {
			content = "[图片]"
		}
		result.Items[i] = DeliveryItemResult{
			Index: item.Index, Kind: item.Kind, Status: DeliveryPending,
			AssetID: item.AssetID, Content: content,
			ReplyTo: item.ReplyTo, Mentions: append([]int64(nil), item.Mentions...),
		}
	}
	if len(items) == 0 {
		result.Status = DeliveryResultEmpty
		result.FinishedAt = time.Now()
		return result
	}

	for i, item := range items {
		if isDeliveryCancelled(ctx, request.Cancel) {
			markRemainingDeliveryItems(result.Items, i, DeliveryCancelled, "delivery cancelled")
			break
		}
		if err := waitBeforeDeliveryWithCancel(ctx, request.Cancel, nextDeliveryDelay()); err != nil {
			status := DeliveryCancelled
			if !isDeliveryCancelled(ctx, request.Cancel) {
				status = DeliveryFailed
			}
			markRemainingDeliveryItems(result.Items, i, status, err.Error())
			if status == DeliveryFailed && result.Error == "" {
				result.Error = err.Error()
			}
			break
		}

		itemResult := &result.Items[i]
		itemResult.Status = DeliverySending
		itemResult.StartedAt = time.Now()
		oneBotText := item.OneBotText
		if item.Kind == "image" {
			asset, err := assets.LookupImageAsset(item.AssetID)
			if err != nil {
				itemResult.Status = DeliveryFailed
				itemResult.Error = fmt.Sprintf("image asset %q: %v", item.AssetID, err)
				result.Error = itemResult.Error
				markRemainingDeliveryItems(result.Items, i+1, DeliverySkipped, "not attempted after delivery failure")
				break
			}
			fileValue, err := assets.ResolveImageAssetCQFile(asset)
			if err != nil {
				itemResult.Status = DeliveryFailed
				itemResult.Error = fmt.Sprintf("image asset %q: %v", item.AssetID, err)
				result.Error = itemResult.Error
				markRemainingDeliveryItems(result.Items, i+1, DeliverySkipped, "not attempted after delivery failure")
				break
			}
			oneBotText = fmt.Sprintf("[CQ:image,file=%s]", fileValue)
		}
		var writtenAt time.Time
		messageID, err := sendTargetDeliveryItem(ctx, conn, request.UserID, request.GroupID, oneBotText, item.ReplyTo, item.Mentions, connect.APIWriteOptions{
			Guard: func(write func() error) error {
				if request.GroupID > 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
					return write()
				}
				return state.GetManager().WriteUserReply(ctx, request.SessionID, request.UserRevision, func() error {
					if request.Proactive && state.GetManager().HasPendingOrRunningUserTurn(request.SessionID) {
						return context.Canceled
					}
					if isDeliveryCancelled(ctx, request.Cancel) {
						return context.Canceled
					}
					return write()
				})
			},
			OnWritten: func() {
				writtenAt = time.Now()
				result.FirstCommitted = true
				state.GetManager().MarkDeliveryCommitted(request.SessionID, request.TurnID)
			},
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || (writtenAt.IsZero() && isDeliveryCancelled(ctx, request.Cancel)) {
				itemResult.Status = DeliveryCancelled
				itemResult.Error = "delivery cancelled"
				markRemainingDeliveryItems(result.Items, i+1, DeliveryCancelled, "delivery cancelled")
			} else {
				itemResult.Status = DeliveryFailed
				itemResult.Error = err.Error()
				if result.Error == "" {
					result.Error = err.Error()
				}
				markRemainingDeliveryItems(result.Items, i+1, DeliverySkipped, "not attempted after delivery failure")
			}
			break
		}

		itemResult.Status = DeliveryDelivered
		itemResult.DeliveredAt = writtenAt
		itemResult.MessageID = messageID
		result.FirstCommitted = true
	}

	result.DeliveredCount, result.FailedCount, result.CancelledCount = countDeliveryItems(result.Items)
	result.DeliveredText, result.DeliveredContent = deliveredContent(result.Items, items)
	result.Status = deliveryResultStatus(result.Items, result.DeliveredCount, result.FailedCount, result.CancelledCount)
	result.Retryable = result.Status == DeliveryResultFailed || result.Status == DeliveryResultPartial
	result.FinishedAt = time.Now()
	return result
}

func sendDeliveryItem(ctx context.Context, conn *websocket.Conn, userID int64, message string) (int64, error) {
	return sendDeliveryItemWithOptions(ctx, conn, userID, message, connect.APIWriteOptions{})
}

func sendDeliveryItemWithOptions(ctx context.Context, conn *websocket.Conn, userID int64, message string, options connect.APIWriteOptions) (int64, error) {
	return sendTargetDeliveryItem(ctx, conn, userID, 0, message, 0, nil, options)
}

func sendTargetDeliveryItem(ctx context.Context, conn *websocket.Conn, userID, groupID int64, message string, replyTo int64, mentions []int64, options connect.APIWriteOptions) (int64, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	written := false
	onWritten := options.OnWritten
	options.OnWritten = func() {
		written = true
		if onWritten != nil {
			onWritten()
		}
	}
	action := "send_private_msg"
	messagePayload := buildOneBotMessagePayload(message, replyTo, mentions)
	var params any = map[string]any{"user_id": userID, "message": messagePayload}
	if groupID > 0 {
		action = "send_group_msg"
		params = map[string]any{"group_id": groupID, "message": messagePayload}
	}
	resp, err := connect.CallAPIContext(ctx, conn, action, params, options)
	if err != nil {
		// A missing receipt does not undo a successful handoff. An explicit
		// OneBot rejection still counts as failure and is reported normally.
		if groupID == 0 && written && resp.Status == "" && resp.RetCode == 0 {
			utils.Warn("message submitted to OneBot, receipt unavailable: %v", err)
			return 0, nil
		}
		utils.Error("send private message failed: %v", err)
		return 0, err
	}
	return parseMessageID(resp.Data), nil
}

func buildOneBotMessagePayload(text string, replyTo int64, mentions []int64) any {
	if replyTo <= 0 && len(mentions) == 0 {
		return text
	}
	segments := make([]map[string]any, 0, 2+len(mentions))
	if replyTo > 0 {
		segments = append(segments, map[string]any{
			"type": "reply",
			"data": map[string]any{"id": strconv.FormatInt(replyTo, 10)},
		})
	}
	for _, userID := range mentions {
		if userID <= 0 {
			continue
		}
		segments = append(segments, map[string]any{
			"type": "at",
			"data": map[string]any{"qq": strconv.FormatInt(userID, 10)},
		})
	}
	segments = append(segments, map[string]any{
		"type": "text",
		"data": map[string]any{"text": text},
	})
	return segments
}

func requestOutboundMessages(request DeliveryRequest) []OutboundMessage {
	if len(request.Segments) > 0 {
		return ParseStructuredOutboundMessages(request.Segments, request.ReplyToMessageID)
	}
	return ParseOutboundMessages(request.Reply)
}

// deliverItem sends one already-expanded outbound message. DeliverReply is
// responsible for pacing and aggregate state; this helper keeps the per-item
// behavior available for focused service tests and future retry paths.
func deliverItem(ctx context.Context, conn *websocket.Conn, userID int64, item OutboundMessage) DeliveryItemResult {
	result := DeliveryItemResult{Index: item.Index, Kind: item.Kind, AssetID: item.AssetID, Status: DeliverySending, StartedAt: time.Now()}
	message := item.OneBotText
	if item.Kind == "image" {
		asset, err := assets.LookupImageAsset(item.AssetID)
		if err == nil {
			var fileValue string
			fileValue, err = assets.ResolveImageAssetCQFile(asset)
			if err == nil {
				message = fmt.Sprintf("[CQ:image,file=%s]", fileValue)
			}
		}
		if err != nil {
			result.Status = DeliveryFailed
			result.Error = err.Error()
			return result
		}
	}
	messageID, err := sendDeliveryItem(ctx, conn, userID, message)
	if err != nil {
		if contextErr(ctx) != nil {
			result.Status = DeliveryCancelled
		} else {
			result.Status = DeliveryFailed
		}
		result.Error = err.Error()
		return result
	}
	result.Status = DeliveryDelivered
	result.MessageID = messageID
	result.DeliveredAt = time.Now()
	return result
}

// waitBeforeDelivery waits for the configured pacing delay and can be
// interrupted by context cancellation.
func waitBeforeDelivery(ctx context.Context, delay time.Duration) error {
	return waitBeforeDeliveryWithCancel(ctx, nil, delay)
}

func waitBeforeDeliveryWithCancel(ctx context.Context, cancel <-chan struct{}, delay time.Duration) error {
	if delay <= 0 {
		if err := contextErr(ctx); err != nil {
			return err
		}
		select {
		case <-cancel:
			return context.Canceled
		default:
			return nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-cancel:
		return context.Canceled
	}
}

func contextErr(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func isDeliveryCancelled(ctx context.Context, cancel <-chan struct{}) bool {
	if contextErr(ctx) != nil {
		return true
	}
	select {
	case <-cancel:
		return true
	default:
		return false
	}
}

func markRemainingDeliveryItems(items []DeliveryItemResult, from int, status DeliveryStatus, reason string) {
	for i := from; i < len(items); i++ {
		if items[i].Status != DeliveryPending {
			continue
		}
		items[i].Status = status
		items[i].Error = reason
	}
}

func countDeliveryItems(items []DeliveryItemResult) (delivered, failed, cancelled int) {
	for _, item := range items {
		switch item.Status {
		case DeliveryDelivered:
			delivered++
		case DeliveryFailed:
			failed++
		case DeliveryCancelled:
			cancelled++
		}
	}
	return
}

func deliveryResultStatus(items []DeliveryItemResult, delivered, failed, cancelled int) string {
	if len(items) == 0 {
		return DeliveryResultEmpty
	}
	if delivered == len(items) {
		return DeliveryResultDelivered
	}
	if delivered > 0 {
		return DeliveryResultPartial
	}
	if cancelled > 0 && failed == 0 {
		return DeliveryResultCancelled
	}
	return DeliveryResultFailed
}

func deliveredContent(results []DeliveryItemResult, items []OutboundMessage) (string, string) {
	textParts := make([]string, 0, len(results))
	contentParts := make([]string, 0, len(results))
	for i, result := range results {
		if result.Status != DeliveryDelivered || i >= len(items) {
			continue
		}
		if items[i].Kind == "image" {
			contentParts = append(contentParts, "[图片]")
			continue
		}
		value := strings.TrimSpace(items[i].Content)
		if value != "" {
			textParts = append(textParts, value)
			contentParts = append(contentParts, value)
		}
	}
	return strings.Join(textParts, " "), strings.Join(contentParts, " ")
}

// OneBot message IDs are parsed by this helper for callers that provide an
// API response hook. It accepts both numeric and string encodings.
func parseMessageID(data json.RawMessage) int64 {
	var payload struct {
		MessageID json.RawMessage `json:"message_id"`
	}
	if json.Unmarshal(data, &payload) != nil || len(payload.MessageID) == 0 {
		return 0
	}
	var number int64
	if json.Unmarshal(payload.MessageID, &number) == nil {
		return number
	}
	var value string
	if json.Unmarshal(payload.MessageID, &value) == nil {
		number, _ = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	}
	return number
}

func updateInterruptedReply(request DeliveryRequest, result DeliveryResult) {
	sessionID := request.SessionID
	turnID := request.TurnID
	if result.Status == DeliveryResultDelivered {
		state.GetManager().ClearInterruptedReply(sessionID, "resumed")
		return
	}
	if result.DeliveredCount == 0 {
		return
	}

	items := requestOutboundMessages(request)
	delivered := make([]string, 0)
	undelivered := make([]string, 0)
	for index, item := range items {
		if index >= len(result.Items) {
			break
		}
		value := item.Content
		if item.Kind == "image" {
			value = "[图片]"
		}
		if strings.TrimSpace(value) == "" {
			continue
		}
		if result.Items[index].Status == DeliveryDelivered {
			delivered = append(delivered, value)
		} else {
			undelivered = append(undelivered, value)
		}
	}
	if len(undelivered) == 0 {
		return
	}
	state.GetManager().SetInterruptedReply(sessionID, state.InterruptedReply{
		SourceTurnID:        turnID,
		DeliveredSegments:   delivered,
		UndeliveredSegments: undelivered,
		Summary:             fmt.Sprintf("上一轮回复已有 %d 段成功发送，后续内容未发送。未发送内容：%s", len(delivered), strings.Join(undelivered, " ")),
		Status:              "pending",
	})
}
