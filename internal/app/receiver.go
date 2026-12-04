package app

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/inbound"
	"project-yume/internal/metrics"
	"project-yume/internal/model"
	"project-yume/internal/utils"

	"github.com/gorilla/websocket"
)

type messageReceiverOptions struct {
	groupObserver        func(context.Context, model.Msg) error
	oneBotHealthObserver func(context.Context, model.Response)
	forwardExpander      forwardExpander
	forwardConcurrency   int
	forwardTimeout       time.Duration
}

func startMessageReceiver(c *websocket.Conn, msgChan chan model.Msg, ctx context.Context, options ...messageReceiverOptions) error {
	var option messageReceiverOptions
	if len(options) > 0 {
		option = options[0]
	}
	dispatchCtx, cancelDispatch := context.WithCancel(ctx)
	defer cancelDispatch()
	expander := option.forwardExpander
	if expander == nil {
		expander = newOneBotForwardResolver(c)
	}
	concurrency := option.forwardConcurrency
	timeout := option.forwardTimeout
	if concurrency <= 0 || timeout <= 0 {
		cfg := config.GetConfig()
		if concurrency <= 0 {
			concurrency = cfg.OneBotForwardConcurrency
		}
		if timeout <= 0 {
			timeout = time.Duration(cfg.OneBotForwardTimeoutMs) * time.Millisecond
		}
	}
	dispatcher := newForwardDispatcher(
		dispatchCtx,
		expander,
		concurrency,
		timeout,
		func(deliverCtx context.Context, msg model.Msg) error {
			if msg.Type == 0 && option.groupObserver != nil {
				if err := option.groupObserver(deliverCtx, msg); err != nil {
					return fmt.Errorf("persist group observation: %w", err)
				}
				return nil
			}
			select {
			case msgChan <- msg:
				return nil
			case <-deliverCtx.Done():
				return deliverCtx.Err()
			}
		},
		func(error) {
			// Unblock ReadMessage when downstream persistence reports a fatal
			// error; the receiver returns that original error below.
			_ = c.Close()
		},
	)
	defer func() {
		dispatcher.Close()
		close(msgChan)
	}()

	for {
		select {
		case <-ctx.Done():
			utils.Info("消息接收器已停止")
			cancelDispatch()
			if err := dispatcher.Err(); err != nil {
				return err
			}
			return ctx.Err()
		default:
			_, message, err := c.ReadMessage()
			if err != nil {
				utils.Error("读取消息失败: %v", err)
				cancelDispatch()
				if dispatchErr := dispatcher.Err(); dispatchErr != nil {
					return dispatchErr
				}
				return err
			}

			utils.Info("接收到消息: %s", message)

			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(message, &envelope); err == nil {
				if _, hasPostType := envelope["post_type"]; !hasPostType {
					if connect.DispatchAPIResponse(message) {
						continue
					}
				}
			}

			metrics.IncCounter(
				"bot_ws_messages_total",
				"Total WebSocket messages by lifecycle result.",
				map[string]string{"result": "received"},
			)

			var msg model.Response
			err = json.Unmarshal(message, &msg)
			if err != nil {
				utils.Error("消息反序列化失败: %v", err)
				metrics.IncCounter(
					"bot_ws_messages_total",
					"Total WebSocket messages by lifecycle result.",
					map[string]string{"result": "decode_error"},
				)
				continue
			}
			// Lifecycle, heartbeat, notice, request and self-sent events must not
			// enter the message pipeline or interrupt an active delivery.
			if msg.Post_type != "message" || (msg.Message_type != "private" && msg.Message_type != "group") {
				if option.oneBotHealthObserver != nil {
					option.oneBotHealthObserver(ctx, msg)
				}
				continue
			}
			if msg.Self_id != 0 && msg.User_id == msg.Self_id {
				continue
			}
			internalMsg := model.Msg{
				RawEvent:  append(json.RawMessage(nil), message...),
				SelfID:    msg.Self_id,
				Nickname:  msg.Sender.Nickname,
				Message:   msg.Raw_message,
				Parts:     buildIncomingMessageParts(msg),
				User_id:   msg.User_id,
				Group_id:  msg.Group_id,
				MessageID: msg.Message_id,
				Time:      msg.Time,
				Type: func() int {
					if msg.Message_type == "group" {
						return 0
					}
					return 1
				}(),
			}

			for _, segment := range msg.Message {
				if segment.Type == "at" {
					id, _ := strconv.ParseInt(decodeIncomingSegmentValue(segment.Data["qq"]), 10, 64)
					if id > 0 {
						internalMsg.Mentions = append(internalMsg.Mentions, id)
					}
				}
				if segment.Type == "reply" {
					internalMsg.ReplyTo, _ = strconv.ParseInt(decodeIncomingSegmentValue(segment.Data["id"]), 10, 64)
				}
			}
			if msg.Sender.Card != "" {
				internalMsg.Nickname = msg.Sender.Card
			}
			if internalMsg.Type != 0 || option.groupObserver == nil {
				var accepted bool
				internalMsg, accepted = inbound.RegisterUserMessage(internalMsg)
				if !accepted {
					continue
				}
			}
			if !dispatcher.Submit(msg, internalMsg) {
				cancelDispatch()
				if err := dispatcher.Err(); err != nil {
					return err
				}
				return fmt.Errorf("forward dispatcher rejected incoming message")
			}
		}
	}
}

func buildMessageSegmentParts(segments []model.ReMessage) []model.MessagePart {
	parts := make([]model.MessagePart, 0, len(segments))
	for _, segment := range segments {
		switch segment.Type {
		case "text":
			text := decodeIncomingSegmentValue(segment.Data["text"])
			if text == "" {
				continue
			}
			parts = append(parts, model.MessagePart{
				Type: "text",
				Text: text,
			})
		case "image":
			parts = append(parts, model.MessagePart{
				Type: "image",
				URL:  decodeIncomingSegmentValue(segment.Data["url"]),
				File: decodeIncomingSegmentValue(segment.Data["file"]),
			})
		}
	}
	return parts
}

func buildIncomingMessageParts(resp model.Response) []model.MessagePart {
	parts := buildMessageSegmentParts(resp.Message)

	if len(parts) > 0 {
		return parts
	}

	raw := strings.TrimSpace(resp.Raw_message)
	if raw == "" {
		return nil
	}
	if utils.IsCQImage(raw) {
		return []model.MessagePart{{
			Type: "image",
			URL:  strings.TrimSpace(utils.ExtractImageURL(raw)),
			File: strings.TrimSpace(utils.ExtractImageFile(raw)),
		}}
	}
	return []model.MessagePart{{
		Type: "text",
		Text: raw,
	}}
}

func decodeIncomingSegmentValue(value json.RawMessage) string {
	var decoded string
	if len(value) == 0 || string(value) == "null" {
		return ""
	}
	if err := json.Unmarshal(value, &decoded); err != nil {
		var number json.Number
		if json.Unmarshal(value, &number) == nil {
			if _, err := number.Int64(); err == nil {
				return number.String()
			}
		}
		return ""
	}
	return strings.TrimSpace(html.UnescapeString(decoded))
}
