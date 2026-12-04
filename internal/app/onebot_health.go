package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/metrics"
	"project-yume/internal/model"
	"project-yume/internal/utils"
)

const oneBotHealthNotificationTimeout = 10 * time.Second

type oneBotHealthState uint8

const (
	oneBotHealthUnknown oneBotHealthState = iota
	oneBotHealthHealthy
	oneBotHealthUnhealthy
)

type oneBotOfflineNotice struct {
	online bool
	good   bool
}

type oneBotHealthTracker struct {
	mu    sync.Mutex
	state oneBotHealthState
}

func newOneBotHealthTracker() *oneBotHealthTracker {
	return &oneBotHealthTracker{state: oneBotHealthUnknown}
}

func (t *oneBotHealthTracker) transition(healthy bool) oneBotHealthState {
	t.mu.Lock()
	defer t.mu.Unlock()
	previous := t.state
	if healthy {
		t.state = oneBotHealthHealthy
	} else {
		t.state = oneBotHealthUnhealthy
	}
	return previous
}

type oneBotHealthNotifier struct {
	conn         *websocket.Conn
	tracker      *oneBotHealthTracker
	targetUserID func() int64
	send         func(context.Context, int64, string) error
	notices      chan oneBotOfflineNotice
}

func newOneBotHealthNotifier(conn *websocket.Conn, tracker *oneBotHealthTracker) *oneBotHealthNotifier {
	notifier := &oneBotHealthNotifier{
		conn:    conn,
		tracker: tracker,
		notices: make(chan oneBotOfflineNotice, 1),
		targetUserID: func() int64 {
			return config.GetConfig().OneBotOfflineNotifyUserID
		},
	}
	if notifier.tracker == nil {
		notifier.tracker = newOneBotHealthTracker()
	}
	notifier.send = func(ctx context.Context, userID int64, message string) error {
		_, err := connect.CallAPIContext(ctx, notifier.conn, "send_private_msg", model.UserMessageParams{
			User_id: userID,
			Message: message,
		})
		return err
	}
	return notifier
}

func (n *oneBotHealthNotifier) Observe(_ context.Context, response model.Response) {
	if n == nil || response.Post_type != "meta_event" || response.Meta_event_type != "heartbeat" || response.Status == nil {
		return
	}
	healthy := response.Status.Online && response.Status.Good
	targetUserID := n.targetUserID()

	previous := n.tracker.transition(healthy)
	next := oneBotHealthHealthy
	if !healthy {
		next = oneBotHealthUnhealthy
	}

	if previous == next {
		return
	}
	stateLabel := "healthy"
	if !healthy {
		stateLabel = "unhealthy"
	}
	metrics.IncCounter(
		"bot_onebot_health_transitions_total",
		"OneBot heartbeat health transitions.",
		map[string]string{"state": stateLabel},
	)
	if healthy {
		utils.Info("OneBot 健康状态已恢复")
		return
	}
	utils.Warn("OneBot 健康状态异常: online=%t good=%t", response.Status.Online, response.Status.Good)
	if targetUserID <= 0 {
		return
	}
	notice := oneBotOfflineNotice{online: response.Status.Online, good: response.Status.Good}
	select {
	case n.notices <- notice:
	default:
		utils.Warn("OneBot 下线通知队列已满，本次状态变化不重复入队")
	}
}

func (n *oneBotHealthNotifier) Run(ctx context.Context) {
	if n == nil {
		return
	}
	for {
		select {
		case notice := <-n.notices:
			userID := n.targetUserID()
			if userID <= 0 {
				continue
			}
			sendCtx, cancel := context.WithTimeout(ctx, oneBotHealthNotificationTimeout)
			message := fmt.Sprintf(
				"OneBot 健康检查异常（online=%t，good=%t）。机器人可能暂时无法正常收发消息。",
				notice.online,
				notice.good,
			)
			err := n.send(sendCtx, userID, message)
			cancel()
			if err != nil {
				utils.Warn("OneBot 下线通知发送失败(user_id=%d): %v", userID, err)
				continue
			}
			utils.Info("已发送 OneBot 下线通知(user_id=%d)", userID)
		case <-ctx.Done():
			return
		}
	}
}
