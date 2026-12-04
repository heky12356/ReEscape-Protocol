package app

import (
	"context"
	"testing"
	"time"

	"project-yume/internal/model"
)

func heartbeatResponse(online, good bool) model.Response {
	return model.Response{
		Post_type:       "meta_event",
		Meta_event_type: "heartbeat",
		Status:          &model.OneBotHeartbeatStatus{Online: online, Good: good},
	}
}

func TestOneBotHealthNotifierSendsOncePerUnhealthyEpisode(t *testing.T) {
	const targetUserID = int64(123456)
	notifier := newOneBotHealthNotifier(nil, newOneBotHealthTracker())
	notifier.targetUserID = func() int64 { return targetUserID }
	sent := make(chan int64, 4)
	notifier.send = func(_ context.Context, userID int64, message string) error {
		if message == "" {
			t.Error("empty offline notification")
		}
		sent <- userID
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		notifier.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("health notifier did not stop")
		}
	}()

	notifier.Observe(ctx, heartbeatResponse(true, true))
	notifier.Observe(ctx, heartbeatResponse(false, false))
	notifier.Observe(ctx, heartbeatResponse(false, false))
	select {
	case userID := <-sent:
		if userID != targetUserID {
			t.Fatalf("notification target = %d, want %d", userID, targetUserID)
		}
	case <-time.After(time.Second):
		t.Fatal("offline transition was not notified")
	}
	select {
	case userID := <-sent:
		t.Fatalf("same offline episode sent a duplicate notification to %d", userID)
	case <-time.After(100 * time.Millisecond):
	}

	notifier.Observe(ctx, heartbeatResponse(true, true))
	notifier.Observe(ctx, heartbeatResponse(true, false))
	select {
	case <-sent:
	case <-time.After(time.Second):
		t.Fatal("a new unhealthy episode was not notified after recovery")
	}
}

func TestOneBotHealthNotifierRequiresConfiguredPrivateRecipient(t *testing.T) {
	notifier := newOneBotHealthNotifier(nil, newOneBotHealthTracker())
	notifier.targetUserID = func() int64 { return 0 }
	sent := make(chan struct{}, 1)
	notifier.send = func(context.Context, int64, string) error {
		sent <- struct{}{}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		notifier.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("health notifier did not stop")
		}
	}()

	notifier.Observe(ctx, heartbeatResponse(false, false))
	select {
	case <-sent:
		t.Fatal("notification was sent without a configured recipient")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestOneBotHealthNotifierIgnoresHeartbeatWithoutStatus(t *testing.T) {
	notifier := newOneBotHealthNotifier(nil, newOneBotHealthTracker())
	notifier.targetUserID = func() int64 { return 123 }
	notifier.Observe(context.Background(), model.Response{
		Post_type:       "meta_event",
		Meta_event_type: "heartbeat",
	})
	select {
	case notice := <-notifier.notices:
		t.Fatalf("malformed heartbeat queued a notification: %+v", notice)
	default:
	}
}

func TestOneBotHealthStateSurvivesConnectionReplacement(t *testing.T) {
	tracker := newOneBotHealthTracker()
	first := newOneBotHealthNotifier(nil, tracker)
	first.targetUserID = func() int64 { return 123 }
	first.Observe(context.Background(), heartbeatResponse(false, false))
	if len(first.notices) != 1 {
		t.Fatal("initial unhealthy state did not queue a notification")
	}

	second := newOneBotHealthNotifier(nil, tracker)
	second.targetUserID = func() int64 { return 123 }
	second.Observe(context.Background(), heartbeatResponse(false, false))
	if len(second.notices) != 0 {
		t.Fatal("reconnect duplicated a notification for the same unhealthy episode")
	}

	second.Observe(context.Background(), heartbeatResponse(true, true))
	second.Observe(context.Background(), heartbeatResponse(true, false))
	if len(second.notices) != 1 {
		t.Fatal("a new unhealthy episode after recovery was not queued")
	}
}
