package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGroupReplyQueueMergesOnlySameMemberAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	options := PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()}
	p, err := OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Minute)
	events := []GroupEvent{
		{Sequence: 1, GroupID: 42, UserID: 1, MessageID: 101, Role: "user", SelfID: 99, Mentions: []int64{99}, Text: "A question", At: base},
		{Sequence: 2, GroupID: 42, UserID: 2, MessageID: 102, Role: "user", SelfID: 99, Mentions: []int64{99}, Text: "B question", At: base},
		{Sequence: 3, GroupID: 42, UserID: 1, MessageID: 103, Role: "user", SelfID: 99, Text: "A supplement", At: base.Add(500 * time.Millisecond)},
		{Sequence: 4, GroupID: 42, UserID: 3, MessageID: 104, Role: "user", SelfID: 99, Text: "ordinary chat", At: base.Add(600 * time.Millisecond)},
	}
	for range 2 {
		if err = p.QueueGroupReplies(ctx, 42, events, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := p.PendingGroupReplies(ctx, 42, time.Now())
	if err != nil || len(jobs) != 2 {
		t.Fatalf("jobs=%+v err=%v", jobs, err)
	}
	if jobs[0].Target.Text != "A question\nA supplement" || jobs[0].Target.MessageID != 101 || jobs[1].Target.UserID != 2 {
		t.Fatal(jobs)
	}
	if ok, err := p.ClaimGroupReply(ctx, &jobs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := p.ClaimGroupReply(ctx, &jobs[1]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = p.MarkGroupReplySending(ctx, jobs[1].ID); err != nil {
		t.Fatal(err)
	}
	// A later mention from A must wait behind A, but must never disappear.
	events = append(events, GroupEvent{Sequence: 5, GroupID: 42, UserID: 1, MessageID: 105, Role: "user", SelfID: 99, Mentions: []int64{99}, Text: "A later question", At: base.Add(5 * time.Second)})
	if err = p.QueueGroupReplies(ctx, 42, events, time.Second); err != nil {
		t.Fatal(err)
	}
	if ready, err := p.PendingGroupReplies(ctx, 42, time.Now()); err != nil || len(ready) != 0 {
		t.Fatal(ready, err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err = p.RecoverGroupReplies(ctx); err != nil {
		t.Fatal(err)
	}
	ready, err := p.PendingGroupReplies(ctx, 42, time.Now())
	if err != nil || len(ready) != 1 || ready[0].ID != jobs[0].ID {
		t.Fatal(ready, err)
	}
	if err = p.FinishGroupReply(ctx, ready[0], true, nil); err != nil {
		t.Fatal(err)
	}
	ready, err = p.PendingGroupReplies(ctx, 42, time.Now())
	if err != nil || len(ready) != 1 || ready[0].Target.MessageID != 105 {
		t.Fatal(ready, err)
	}
	if err = p.FinishGroupReply(ctx, ready[0], false, errors.New("provider failed")); err != nil {
		t.Fatal(err)
	}
	if ready, err = p.PendingGroupReplies(ctx, 42, time.Now()); err != nil || len(ready) != 0 {
		t.Fatal("retry ignored backoff", ready, err)
	}
	var status, message string
	if err = p.database.QueryRow("SELECT status,error FROM group_reply_jobs WHERE id=?", jobs[1].ID).Scan(&status, &message); err != nil || status != "done" || !strings.Contains(message, "unknown") {
		t.Fatal(status, message, err)
	}
}

func TestDuplicateQuestionTriggersShareRunningJob(t *testing.T) {
	p := queryTestPersistence(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Minute)
	e := GroupEvent{Sequence: 1, GroupID: 42, UserID: 1, Role: "user", SelfID: 99, Mentions: []int64{99}, Text: "这个怎么改？", At: base}
	if err := p.QueueGroupReplies(ctx, 42, []GroupEvent{e}, 0); err != nil {
		t.Fatal(err)
	}
	jobs, err := p.PendingGroupReplies(ctx, 42, time.Now())
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	if ok, err := p.ClaimGroupReply(ctx, &jobs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	e.Sequence = 2
	e.At = base.Add(5 * time.Second)
	if err := p.QueueGroupReplies(ctx, 42, []GroupEvent{e}, 0); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := p.Database().QueryRow("SELECT COUNT(*) FROM group_reply_jobs").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	e.Sequence = 3
	e.Text = "另一个问题"
	e.At = base.Add(6 * time.Second)
	if err := p.QueueGroupReplies(ctx, 42, []GroupEvent{e}, 0); err != nil {
		t.Fatal(err)
	}
	if err := p.Database().QueryRow("SELECT COUNT(*) FROM group_reply_jobs").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestGroupReplyClaimRefreshesMergedPayloadAndDebounce(t *testing.T) {
	p := queryTestPersistence(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Minute)
	events := []GroupEvent{{Sequence: 1, GroupID: 42, UserID: 1, Role: "user", SelfID: 99, Mentions: []int64{99}, Text: "first", At: base}}
	if err := p.QueueGroupReplies(ctx, 42, events, time.Second); err != nil {
		t.Fatal(err)
	}
	jobs, err := p.PendingGroupReplies(ctx, 42, time.Now())
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	events = append(events, GroupEvent{Sequence: 2, GroupID: 42, UserID: 1, Role: "user", SelfID: 99, Text: "supplement", At: base.Add(time.Millisecond)})
	if err = p.QueueGroupReplies(ctx, 42, events, time.Second); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.ClaimGroupReply(ctx, &jobs[0]); err != nil || !ok || !strings.Contains(jobs[0].Target.Text, "supplement") {
		t.Fatal(jobs[0], ok, err)
	}
}

func TestQueueObservedGroupRepliesFindsPreviouslyScannedQuoteAnchor(t *testing.T) {
	p := queryTestPersistence(t)
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)
	_, _, err := p.AppendGroupEvent(ctx, "bot", GroupEvent{GroupID: 42, Role: "assistant", MessageID: 901, At: now, Text: "old reply"})
	if err != nil {
		t.Fatal(err)
	}
	if err = p.QueueObservedGroupReplies(ctx, 42, 0); err != nil {
		t.Fatal(err)
	}
	_, _, err = p.AppendGroupEvent(ctx, "quote", GroupEvent{GroupID: 42, Role: "user", MessageID: 902, UserID: 7, ReplyTo: 901, At: now, Text: "follow-up"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = p.QueueObservedGroupReplies(ctx, 42, 0); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := p.PendingGroupReplies(ctx, 42, time.Now())
	if err != nil || len(jobs) != 1 || jobs[0].Target.MessageID != 902 {
		t.Fatal(jobs, err)
	}
}
