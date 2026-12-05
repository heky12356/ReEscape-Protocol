package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"project-yume/internal/agent"
	"project-yume/internal/config"
	"project-yume/internal/eventlog"
	"project-yume/internal/llm"
	"project-yume/internal/llmcontent"
	"project-yume/internal/memory"
	"project-yume/internal/model"
	"project-yume/internal/modelqueue"
	"project-yume/internal/service"
	"project-yume/internal/state"
	"project-yume/internal/storage"
	"project-yume/internal/utils"

	"github.com/gorilla/websocket"
	openai "github.com/sashabaranov/go-openai"
)

// Observation is a synchronous SQLite append; all model work happens elsewhere.
type GroupChatManager struct {
	persistence     *storage.Persistence
	runtime         *agent.RuntimeHandle
	events          eventlog.Store
	orchestrator    func() *llm.Orchestrator
	mu              sync.Mutex
	hydrated        map[int64]bool
	busy            map[int64]bool
	attempts        map[int64]time.Time
	replyRetries    map[int64]groupReplyRetry
	learningBusy    map[int64]bool
	learnAttempts   map[int64]time.Time
	replyActive     map[int64]int
	memberBusy      map[[2]int64]bool
	deliveryLocks   map[int64]chan struct{}
	compactBusy     map[int64]bool
	compactAttempts map[int64]time.Time
}

type groupReplyRetry struct {
	sequence int64
	failures int
	nextTry  time.Time
}

func (g *GroupChatManager) replyRetryPending(id, sequence int64, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	retry := g.replyRetries[id]
	return retry.sequence == sequence && now.Before(retry.nextTry)
}

func (g *GroupChatManager) recordReplyAttempt(id, sequence int64, failed bool, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !failed {
		delete(g.replyRetries, id)
		return
	}
	if g.replyRetries == nil {
		g.replyRetries = make(map[int64]groupReplyRetry)
	}
	retry := g.replyRetries[id]
	if retry.sequence != sequence {
		retry = groupReplyRetry{sequence: sequence}
	}
	retry.failures = min(retry.failures+1, 5)
	delay := min(30*time.Second*time.Duration(1<<(retry.failures-1)), 5*time.Minute)
	retry.nextTry = now.Add(delay)
	g.replyRetries[id] = retry
}

func NewGroupChatManager(p *storage.Persistence, r *agent.RuntimeHandle, events eventlog.Store) *GroupChatManager {
	return &GroupChatManager{
		persistence: p, runtime: r, events: events,
		hydrated: map[int64]bool{}, busy: map[int64]bool{}, attempts: map[int64]time.Time{},
		learningBusy: map[int64]bool{}, learnAttempts: map[int64]time.Time{},
		replyActive: map[int64]int{}, memberBusy: map[[2]int64]bool{}, deliveryLocks: map[int64]chan struct{}{},
		compactBusy: map[int64]bool{}, compactAttempts: map[int64]time.Time{},
	}
}

func groupEventMessage(e storage.GroupEvent) openai.ChatCompletionMessage {
	if e.Role == "assistant" {
		return openai.ChatCompletionMessage{Role: "assistant", Content: e.Text}
	}
	message, _ := llmcontent.UserMessage(groupEventText(e), e.Parts)
	return message
}

func groupEventText(e storage.GroupEvent) string {
	if e.Role == "assistant" {
		return e.Text
	}
	e.RawEvent = nil // The original protocol payload remains in SQLite, outside prompts.
	data, _ := json.Marshal(e)
	return "【群消息：原始观察资料】\n" + string(data)
}

func (g *GroupChatManager) hydrateLocked(ctx context.Context, id int64) error {
	if g.hydrated[id] {
		return nil
	}
	events, err := g.persistence.GroupEvents(ctx, id, 0, 0)
	if err != nil {
		return err
	}
	history := make([]openai.ChatCompletionMessage, 0, len(events))
	for _, e := range events {
		history = append(history, groupEventMessage(e))
	}
	state.GetManager().ReconcileGroupHistory(id, history)
	g.hydrated[id] = true
	return nil
}

func (g *GroupChatManager) Observe(ctx context.Context, msg model.Msg) error {
	cfg := config.GetConfig()
	policy, allowed := cfg.GroupChat.Policy(msg.Group_id)
	if msg.Type != 0 || !allowed || !policy.Observe {
		return nil
	}
	event := storage.GroupEvent{RawEvent: msg.RawEvent, GroupID: msg.Group_id, MessageID: msg.MessageID, UserID: msg.User_id, Role: "user", At: time.Unix(msg.Time, 0), Text: msg.Message, Nickname: msg.Nickname, ReplyTo: msg.ReplyTo, Mentions: msg.Mentions, SelfID: msg.SelfID, Parts: msg.Parts}
	if msg.Time == 0 {
		event.At = time.Now()
	}
	text := []string{}
	for _, p := range msg.Parts {
		if p.Type == "text" {
			text = append(text, p.Text)
		}
	}
	if len(text) > 0 {
		event.Text = strings.Join(text, "\n")
	}
	key := fmt.Sprintf("incoming:%d", msg.MessageID)
	if msg.MessageID == 0 {
		encoded, _ := json.Marshal(msg)
		key = fmt.Sprintf("incoming:%x", sha256.Sum256(encoded))
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.hydrateLocked(ctx, msg.Group_id); err != nil {
		return err
	}
	stored, inserted, err := g.persistence.AppendGroupEvent(ctx, key, event)
	if err != nil || !inserted {
		return err
	}
	state.GetManager().RecordUserTurn(state.GroupSessionID(msg.Group_id), groupEventMessage(stored), event.At)
	// Personal facts retain the actual author and public scene; no private profile is imported.
	if cfg.EnableLongTermMemory {
		_, facts := service.ExtractStructuredMemory(event.Text)
		memory.GetFactManager().UpsertFacts(msg.User_id, state.GroupSessionID(msg.Group_id), facts)
	}
	return nil
}

func (g *GroupChatManager) snapshot(ctx context.Context, id int64) ([]storage.GroupEvent, []openai.ChatCompletionMessage, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.hydrateLocked(ctx, id); err != nil {
		return nil, nil, err
	}
	events, err := g.persistence.GroupEvents(ctx, id, 0, 0)
	if err != nil {
		return nil, nil, err
	}
	return events, state.GetManager().GetConversation(state.GroupSessionID(id)), nil
}

func (g *GroupChatManager) Run(ctx context.Context, conn *websocket.Conn) {
	if err := g.persistence.RecoverAutonomousTurns(ctx); err != nil {
		utils.Error("recover autonomous turns: %v", err)
		return
	}
	if err := g.persistence.RecoverGroupReplies(ctx); err != nil {
		utils.Error("recover group replies: %v", err)
		return
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var pending sync.WaitGroup
	defer pending.Wait()
	groupCount := len(config.GetConfig().GroupChat.Groups)
	interactionSlots := make(chan struct{}, max(1, min(8, groupCount)))
	learningSlots := make(chan struct{}, max(1, min(3, groupCount)))
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, policy := range config.GetConfig().GroupChat.Groups {
				if !policy.Observe {
					continue
				}
				if err := g.dispatchReplies(ctx, conn, policy.ID, &pending); err != nil && ctx.Err() == nil {
					utils.Warn("group %d reply dispatch: %v", policy.ID, err)
				}
				g.scheduleCompaction(ctx, policy.ID, &pending)
			}
			for _, policy := range config.GetConfig().GroupChat.Groups {
				if !policy.Observe {
					continue
				}
				g.mu.Lock()
				startInteraction := false
				if !g.busy[policy.ID] && time.Since(g.attempts[policy.ID]) >= 3*time.Second {
					select {
					case interactionSlots <- struct{}{}:
						g.busy[policy.ID] = true
						g.attempts[policy.ID] = time.Now()
						startInteraction = true
					default:
					}
				}
				startLearning := false
				if !g.learningBusy[policy.ID] && time.Since(g.learnAttempts[policy.ID]) >= 3*time.Second {
					select {
					case learningSlots <- struct{}{}:
						g.learningBusy[policy.ID] = true
						g.learnAttempts[policy.ID] = time.Now()
						startLearning = true
					default:
					}
				}
				g.mu.Unlock()
				if startInteraction {
					pending.Add(1)
					go func(id int64) {
						defer pending.Done()
						defer func() {
							<-interactionSlots
							g.mu.Lock()
							g.busy[id] = false
							g.mu.Unlock()
						}()
						if err := g.processInteraction(ctx, conn, id); err != nil && ctx.Err() == nil {
							utils.Warn("group %d interaction processing: %v", id, err)
						}
					}(policy.ID)
				}
				if startLearning {
					pending.Add(1)
					go func(id int64) {
						defer pending.Done()
						defer func() {
							<-learningSlots
							g.mu.Lock()
							g.learningBusy[id] = false
							g.mu.Unlock()
						}()
						if err := g.processLearning(ctx, id); err != nil && ctx.Err() == nil {
							utils.Warn("group %d learning processing: %v", id, err)
						}
					}(policy.ID)
				}
			}
		}
	}
}

func (g *GroupChatManager) processInteraction(ctx context.Context, conn *websocket.Conn, id int64) error {
	cfg := config.GetConfig()
	settings := cfg.GroupChat
	policy, ok := settings.Policy(id)
	if !ok || !policy.Observe {
		return nil
	}
	events, history, err := g.snapshot(ctx, id)
	if err != nil || len(events) == 0 {
		return err
	}
	progress, err := g.persistence.GroupProgress(ctx, id)
	if err != nil {
		return err
	}
	// Mentions use a durable queue independent of the autonomous decision cursor.
	if err := g.persistence.QueueGroupReplies(ctx, id, events, time.Duration(cfg.GroupReplyMergeWindowMs)*time.Millisecond); err != nil {
		return err
	}
	own := map[int64]bool{}
	for _, e := range events {
		if e.Role == "assistant" && e.MessageID != 0 {
			own[e.MessageID] = true
		}
	}
	for _, e := range events {
		if e.Sequence > progress.DecidedThrough && groupEventAddressed(e, own) {
			progress.DecidedThrough = events[len(events)-1].Sequence
			return g.persistence.SaveGroupDecisionProgress(ctx, id, progress)
		}
	}
	waiting, err := g.persistence.HasPendingGroupReplies(ctx, id)
	if err != nil || waiting {
		return err
	}
	o := llm.NewDefaultOrchestrator()
	if g.orchestrator != nil {
		o = g.orchestrator()
	}
	now := time.Now()
	_, decisionErr := g.decideReply(modelqueue.Background(ctx), conn, o, id, events, history, progress, now)
	return errors.Join(decisionErr, state.GetManager().Flush())
}

func (g *GroupChatManager) processLearning(ctx context.Context, id int64) error {
	cfg := config.GetConfig()
	settings := cfg.GroupChat
	policy, ok := settings.Policy(id)
	if !ok || !policy.Observe || !policy.Learn || !settings.LearningEnabled || !cfg.EnableStyleLearning {
		return nil
	}
	events, _, err := g.snapshot(ctx, id)
	if err != nil || len(events) == 0 {
		return err
	}
	progress, err := g.persistence.GroupProgress(ctx, id)
	if err != nil {
		return err
	}
	// Bounded, incremental batches use durable source messages, never summaries.
	batchLimit := min(settings.LearnBatchSize, max(1, cfg.ContextWindowTokens/1024))
	batch := []storage.GroupEvent{}
	for _, e := range events {
		if e.Sequence > progress.LearnedThrough {
			batch = append(batch, e)
			if len(batch) >= batchLimit {
				break
			}
		}
	}
	if len(batch) > 0 && (len(batch) >= batchLimit || progress.LastLearned.IsZero() || time.Since(progress.LastLearned) >= time.Duration(settings.LearnIntervalSeconds)*time.Second) {
		// Include only referenced real assistant receipts as feedback context.
		originals := append([]storage.GroupEvent(nil), batch...)
		have := map[int64]bool{}
		for _, e := range batch {
			have[e.Sequence] = true
		}
		for _, e := range originals {
			if e.ReplyTo == 0 {
				continue
			}
			for _, prior := range events {
				if prior.MessageID == e.ReplyTo && !have[prior.Sequence] {
					batch = append(batch, prior)
					have[prior.Sequence] = true
					break
				}
			}
		}
		o := llm.NewDefaultOrchestrator()
		if g.orchestrator != nil {
			o = g.orchestrator()
		}
		if err = service.AnalyzeGroupExpressions(ctx, o, id, batch); err != nil {
			return err
		}
		progress.LearnedThrough = originals[len(originals)-1].Sequence
		progress.LastLearned = time.Now()
		if err = g.persistence.SaveGroupLearningProgress(ctx, id, progress); err != nil {
			return err
		}
	}
	return nil
}

type participationOutcome struct {
	Participate   bool
	Action        string
	MaxSegments   int
	ReplyTo       bool
	MentionTarget bool
	Reason        string
	Evidence      []int64
	ReasonType    string
}

func (g *GroupChatManager) chooseParticipation(ctx context.Context, o *llm.Orchestrator, id int64, events []storage.GroupEvent, decidedThrough int64) (storage.GroupEvent, participationOutcome, error) {
	recent := events[max(0, len(events)-24):]
	bounded := make([]storage.GroupEvent, len(recent))
	copy(bounded, recent)
	for i := range bounded {
		r := []rune(bounded[i].Text)
		bounded[i].Text = string(r[:min(300, len(r))])
		bounded[i].Parts = nil
		bounded[i].RawEvent = nil
	}

	definition := openai.Tool{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "choose_group_participation", Description: "只选择一个 pending_candidates 中的真实群消息；ignore 时 target_sequence 为 0。该工具不直接发言。", Parameters: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["ignore","react","join","answer"]},"target_sequence":{"type":"integer"},"reply_to":{"type":"boolean"},"mention_target":{"type":"boolean"},"max_segments":{"type":"integer","minimum":0,"maximum":3},"confidence":{"type":"number","minimum":0,"maximum":1},"reason":{"type":"string","maxLength":160},"reason_type":{"type":"string","enum":["addressed","unresolved_question","clear_connection","observe"]},"evidence_sequences":{"type":"array","items":{"type":"integer"},"maxItems":6}},"required":["action","target_sequence","reply_to","mention_target","max_segments","reason","reason_type","evidence_sequences"],"additionalProperties":false}`)}}
	timeout := time.Duration(config.GetConfig().GroupDecisionTimeoutMs) * time.Millisecond
	ctx, cancel := context.WithTimeout(llm.WithRequestScope(ctx, state.GroupSessionID(id), utils.NewRequestID("group-decision")), timeout)
	defer cancel()
	request, err := groupParticipationRequest(id, bounded, decidedThrough, definition)
	if err != nil {
		return storage.GroupEvent{}, participationOutcome{}, err
	}
	result, err := o.Complete(ctx, llm.TaskPlanner, request)
	if err != nil {
		return storage.GroupEvent{}, participationOutcome{}, err
	}
	if len(result.Response.Choices) == 0 {
		return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("empty participation response")
	}
	calls := result.Response.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Name != "choose_group_participation" {
		return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("participation tool call required")
	}
	var decision struct {
		Participate   *bool   `json:"participate,omitempty"`
		Action        string  `json:"action,omitempty"`
		Target        int64   `json:"target_sequence"`
		Reason        string  `json:"reason"`
		ReplyTo       bool    `json:"reply_to"`
		MentionTarget bool    `json:"mention_target"`
		MaxSegments   int     `json:"max_segments"`
		Confidence    float64 `json:"confidence,omitempty"`
		Evidence      []int64 `json:"evidence_sequences,omitempty"`
		ReasonType    string  `json:"reason_type,omitempty"`
	}
	// Some OpenAI-compatible providers append model markup after the JSON object
	// inside tool arguments. Decode the first complete object and validate every
	// field used for the decision below.
	if err = json.NewDecoder(strings.NewReader(strings.TrimSpace(calls[0].Function.Arguments))).Decode(&decision); err != nil {
		return storage.GroupEvent{}, participationOutcome{}, err
	}
	action := strings.ToLower(strings.TrimSpace(decision.Action))
	if action == "" && decision.Participate != nil {
		if *decision.Participate {
			action = "join"
		} else {
			action = "ignore"
		}
	}
	switch action {
	case "ignore":
		return storage.GroupEvent{}, participationOutcome{Action: action, Reason: decision.Reason, Evidence: decision.Evidence, ReasonType: decision.ReasonType}, nil
	case "react", "join", "answer":
	default:
		return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("invalid participation action %q", action)
	}
	// Legacy providers may omit the new fields; preserve their parser path.
	// When supplied, evidence must point to real bounded source messages.
	if decision.ReasonType != "" {
		switch decision.ReasonType {
		case "addressed", "unresolved_question", "clear_connection":
		default:
			return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("invalid participation reason type")
		}
		if len(decision.Evidence) == 0 || len(decision.Evidence) > 6 {
			return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("participation evidence required")
		}
		for _, seq := range decision.Evidence {
			found := false
			for _, e := range recent {
				if e.Sequence == seq {
					found = true
					break
				}
			}
			if !found {
				return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("invented participation evidence")
			}
		}
	}
	maxSegments := decision.MaxSegments
	switch action {
	case "react":
		maxSegments = 1
	case "join":
		if maxSegments < 1 || maxSegments > 2 {
			maxSegments = 2
		}
	case "answer":
		if maxSegments < 1 || maxSegments > 3 {
			maxSegments = 3
		}
	}
	for _, event := range recent {
		if event.Sequence == decision.Target && event.Sequence > decidedThrough && event.Role == "user" {
			return event, participationOutcome{
				Participate: true, Action: action, MaxSegments: maxSegments,
				ReplyTo: decision.ReplyTo, MentionTarget: decision.MentionTarget,
				Reason: decision.Reason, Evidence: decision.Evidence, ReasonType: decision.ReasonType,
			}, nil
		}
	}
	return storage.GroupEvent{}, participationOutcome{}, fmt.Errorf("invalid participation target")
}

func (g *GroupChatManager) reply(ctx context.Context, conn *websocket.Conn, id int64, target storage.GroupEvent, events []storage.GroupEvent, history []openai.ChatCompletionMessage, forced bool, outcome participationOutcome, jobs ...*storage.GroupReplyJob) (bool, error) {
	policy, allowed := config.GetConfig().GroupChat.Policy(id)
	if !allowed || !policy.Observe || (!forced && (!policy.Participate || !config.GetConfig().GroupChat.Autonomous)) {
		return false, nil
	}
	runtime := g.runtime.Get()
	if runtime == nil {
		return false, fmt.Errorf("group reply runtime unavailable")
	}
	turnID := utils.NewRequestID("group-reply")
	if forced && len(jobs) > 0 && jobs[0] != nil {
		turnID = fmt.Sprintf("group-direct:%d", jobs[0].ID)
	}
	if !forced {
		turnID = fmt.Sprintf("group-auto:%d:%d", id, target.Sequence)
	}
	started := time.Now()
	if err := g.logGroupTurn(ctx, turnID, id, target.UserID, "group_reply_started", map[string]any{"target_sequence": target.Sequence, "direct": forced, "participation": outcome}); err != nil {
		return false, err
	}
	trigger := "direct"
	autonomousDelivered := false
	if !forced {
		trigger = "autonomous"
		settings := config.GetConfig().GroupChat
		reserved, reserveErr := g.persistence.ReserveGroupTurn(ctx, id, target.Sequence, turnID, settings.MaxRepliesPerHour, time.Duration(settings.CooldownSeconds)*time.Second, time.Now())
		if reserveErr != nil || !reserved {
			return false, reserveErr
		}
		defer func() {
			if err := g.persistence.FinishAutonomousTurn(context.WithoutCancel(ctx), turnID, autonomousDelivered, time.Now()); err != nil {
				utils.Error("release group turn: %v", err)
			}
		}()
	}
	sid := state.GroupSessionID(id)
	history, checkpoint := state.GetManager().WorkingHistory(sid)
	previousUser, previousAssistant, previousInteraction := groupPreviousMessageTimes(events, target.Sequence)
	var reviewedThrough int64
	turn := agent.NewTurnContext(agent.TurnInput{
		RequestID:                  turnID,
		TurnID:                     turnID,
		SessionID:                  sid,
		UserID:                     target.UserID,
		GroupID:                    id,
		ChatType:                   0,
		Message:                    groupEventText(target),
		Parts:                      target.Parts,
		ReferenceTime:              time.Now(),
		PreviousUserMessageAt:      previousUser,
		PreviousAssistantMessageAt: previousAssistant,
		PreviousInteractionAt:      previousInteraction,
		ReplyGuidance:              buildParticipationReplyGuidance(outcome, forced),
		HistorySnapshot:            history,
		WorkingContextSnapshot:     &checkpoint,
		StartedAt:                  target.At,
		EndedAt:                    target.At,
		ReviewDraft:                g.groupDraftReviewer(id, target, forced, outcome, &reviewedThrough),
	})
	result, err := runtime.RunTurn(modelqueue.Foreground(ctx), turn)
	if len(result.Events) > 0 && g.events != nil {
		err = errors.Join(err, g.events.Append(context.WithoutCancel(ctx), result.Events...))
	}
	if err != nil {
		return false, err
	}
	if err := g.logGroupTurn(ctx, turnID, id, target.UserID, "group_reply_generated", map[string]any{"should_send": result.ShouldSend, "final_body": result.FinalReply.Content, "segments": result.FinalReply.Segments, "elapsed_ms": time.Since(started).Milliseconds(), "direct": forced}); err != nil {
		return false, err
	}
	if !result.ShouldSend || strings.TrimSpace(result.FinalReply.Content) == "" {
		return false, nil
	}
	// Recheck live group permission after model latency.
	policy, allowed = config.GetConfig().GroupChat.Policy(id)
	if !allowed || !policy.Observe || (!forced && (!policy.Participate || !config.GetConfig().GroupChat.Autonomous)) {
		return false, nil
	}
	deliveryRequest := deliveryRequestFromFinalReply(service.DeliveryRequest{
		GroupID: id, UserID: target.UserID, SessionID: sid,
		TurnID: turnID, EventStore: g.events,
	}, result.FinalReply)
	if (forced || outcome.ReplyTo) && deliveryRequest.ReplyToMessageID == 0 {
		deliveryRequest.ReplyToMessageID = target.MessageID
	}
	allowedUsers := make(map[int64]bool)
	knownMessages := make(map[int64]bool)
	for _, event := range events {
		if event.UserID > 0 {
			allowedUsers[event.UserID] = true
		}
		if event.MessageID != 0 {
			knownMessages[event.MessageID] = true
		}
	}
	if target.SelfID > 0 {
		delete(allowedUsers, target.SelfID)
	}
	if deliveryRequest.ReplyToMessageID != 0 && !knownMessages[deliveryRequest.ReplyToMessageID] {
		deliveryRequest.ReplyToMessageID = 0
	}
	for i := range deliveryRequest.Segments {
		deliveryRequest.Segments[i].Mentions = filterKnownMentions(deliveryRequest.Segments[i].Mentions, allowedUsers)
	}
	if outcome.MentionTarget && len(deliveryRequest.Segments) > 0 && len(deliveryRequest.Segments[0].Mentions) == 0 {
		deliveryRequest.Segments[0].Mentions = filterKnownMentions([]int64{target.UserID}, allowedUsers)
	}
	if outcome.MaxSegments > 0 {
		deliveryRequest.Segments = capStructuredReplySegments(deliveryRequest.Segments, outcome.MaxSegments)
	}
	unlock, err := g.lockGroupDelivery(ctx, id)
	if err != nil {
		return false, err
	}
	defer unlock()
	// Permission and context are checked again while holding the delivery lock.
	policy, allowed = config.GetConfig().GroupChat.Policy(id)
	if !allowed || !policy.Observe || (!forced && (!policy.Participate || !config.GetConfig().GroupChat.Autonomous)) {
		return false, nil
	}
	if !forced {
		settings := config.GetConfig().GroupChat
		liveProgress, progressErr := g.persistence.GroupProgress(ctx, id)
		if progressErr != nil {
			return false, progressErr
		}
		if !liveProgress.LastReplied.IsZero() && time.Since(liveProgress.LastReplied) < time.Duration(settings.CooldownSeconds)*time.Second {
			return false, g.logGroupTurn(ctx, turnID, id, target.UserID, "group_reply_cancelled", map[string]any{"reason": "cooldown_changed_during_generation"})
		}
		n, countErr := g.persistence.AutonomousTurnsLastHour(ctx, id, time.Now())
		if countErr != nil {
			return false, countErr
		}
		if autonomousReplyLimitReached(settings.MaxRepliesPerHour, n) {
			return false, g.logGroupTurn(ctx, turnID, id, target.UserID, "group_reply_cancelled", map[string]any{"reason": "hour_budget_changed"})
		}
		latest, _, snapshotErr := g.snapshot(ctx, id)
		if snapshotErr != nil {
			return false, snapshotErr
		}
		if len(latest) > 0 && latest[len(latest)-1].Sequence > reviewedThrough {
			return false, g.logGroupTurn(ctx, turnID, id, target.UserID, "group_reply_cancelled", map[string]any{"reason": "context_changed_after_review"})
		}
	}
	if len(jobs) > 0 && jobs[0] != nil {
		if err := g.persistence.MarkGroupReplySending(ctx, jobs[0].ID); err != nil {
			return false, err
		}
	}
	delivery := service.DeliverTurnReply(ctx, conn, deliveryRequest)
	var deliveryEventErr error
	if g.events != nil {
		deliveryEventErr = g.events.Append(context.WithoutCancel(ctx), deliveryEvents(delivery, target.UserID)...)
	}
	if delivery.DeliveredCount == 0 {
		// A shutdown before any socket write is safe to retry after restart.
		attempted := delivery.FirstCommitted || delivery.Status != service.DeliveryResultCancelled
		return attempted, errors.Join(deliveryEventErr, fmt.Errorf("group delivery failed (%s): %s", delivery.Status, delivery.Error))
	}
	if !forced {
		autonomousDelivered = true
		deliveryEventErr = errors.Join(deliveryEventErr, g.persistence.FinishAutonomousTurn(context.WithoutCancel(ctx), turnID, true, time.Now()))
	}
	deliveryEventErr = errors.Join(deliveryEventErr, g.persistence.RecordGroupReplyTime(context.WithoutCancel(ctx), id, time.Now()))
	// Only confirmed actual sends become assistant history or feedback targets.
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, item := range delivery.Items {
		if item.Status != service.DeliveryDelivered {
			continue
		}
		event := storage.GroupEvent{
			TurnID: turnID, Trigger: trigger,
			GroupID: id, MessageID: item.MessageID, UserID: target.SelfID,
			Role: "assistant", At: item.DeliveredAt, Text: item.Content,
			ReplyTo: item.ReplyTo, Mentions: append([]int64(nil), item.Mentions...),
			SelfID: target.SelfID,
		}
		stored, inserted, err := g.persistence.AppendGroupEvent(context.WithoutCancel(ctx), fmt.Sprintf("outgoing:%s:%d", turnID, item.Index), event)
		if err != nil {
			return true, err
		}
		if inserted {
			state.GetManager().RecordAssistantTurn(sid, stored.Text, event.At, false)
		}
	}
	memory.GetStyleManager().RecordUsage(config.GetConfig().Character, -id, sid, delivery.DeliveredContent, turn.UsedStyleIDs())
	return true, errors.Join(deliveryEventErr, state.GetManager().Flush())
}

func groupPreviousMessageTimes(events []storage.GroupEvent, through int64) (user, assistant, interaction time.Time) {
	for _, event := range events {
		if event.Sequence >= through || event.At.IsZero() {
			continue
		}
		switch event.Role {
		case "user":
			if event.At.After(user) {
				user = event.At
			}
		case "assistant":
			if event.At.After(assistant) {
				assistant = event.At
			}
		}
		if event.At.After(interaction) {
			interaction = event.At
		}
	}
	return user, assistant, interaction
}

func filterKnownMentions(mentions []int64, allowed map[int64]bool) []int64 {
	result := make([]int64, 0, len(mentions))
	seen := make(map[int64]bool, len(mentions))
	for _, userID := range mentions {
		if userID <= 0 || !allowed[userID] || seen[userID] {
			continue
		}
		seen[userID] = true
		result = append(result, userID)
	}
	return result
}

func capStructuredReplySegments(segments []service.DeliverySegment, limit int) []service.DeliverySegment {
	if limit <= 0 || len(segments) <= limit {
		return segments
	}
	segments = append([]service.DeliverySegment(nil), segments...)
	mergeAt := limit - 1
	texts := make([]string, 0, len(segments)-mergeAt)
	mentions := append([]int64(nil), segments[mergeAt].Mentions...)
	seen := make(map[int64]bool, len(mentions))
	for _, userID := range mentions {
		seen[userID] = true
	}
	for _, segment := range segments[mergeAt:] {
		texts = append(texts, segment.Text)
		for _, userID := range segment.Mentions {
			if seen[userID] {
				continue
			}
			seen[userID] = true
			mentions = append(mentions, userID)
		}
	}
	segments[mergeAt] = service.DeliverySegment{
		Text:     strings.Join(texts, "\n"),
		Mentions: mentions,
	}
	return segments[:limit]
}

func buildParticipationReplyGuidance(outcome participationOutcome, forced bool) string {
	if forced {
		return "这是被 @ 或引用触发的强制回复。直接回答当前问题；引用会由系统关联到入站消息，不要额外解释投递机制。"
	}
	switch outcome.Action {
	case "react":
		return "这是自主短反应：只发 1 段，保持简短自然，不要扩展成正式回答。"
	case "join":
		return "这是在延续当前群聊线程：优先发 1 段，最多 2 段，补充一句自然接话，不要重复机器人或其他人已经说过的话。"
	case "answer":
		return "自主判断认为需要实质性回答：保持简洁，最多 3 段；只有确有需要时才引用目标消息或原生 @ 成员。"
	default:
		return ""
	}
}

func (g *GroupChatManager) decideReply(ctx context.Context, conn *websocket.Conn, o *llm.Orchestrator, id int64, events []storage.GroupEvent, history []openai.ChatCompletionMessage, progress storage.GroupProgress, now time.Time) (storage.GroupProgress, error) {
	settings := config.GetConfig().GroupChat
	policy, ok := settings.Policy(id)
	if !ok || !policy.Observe {
		return progress, nil
	}
	var target storage.GroupEvent
	forced := false
	outcome := participationOutcome{}
	pending := false
	ownIDs := map[int64]bool{}
	for _, e := range events {
		if e.Role == "assistant" && e.MessageID != 0 {
			ownIDs[e.MessageID] = true
		}
	}
	for _, e := range events {
		if e.Sequence <= progress.DecidedThrough || e.Role != "user" {
			continue
		}
		pending = true
		addressed := ownIDs[e.ReplyTo]
		for _, uid := range e.Mentions {
			addressed = addressed || (e.SelfID != 0 && uid == e.SelfID)
		}
		if addressed {
			target = e
			forced = true
		}
	}
	if !pending || (!forced && !progress.LastDecided.IsZero() && now.Sub(progress.LastDecided) < time.Duration(settings.DecisionIntervalSeconds)*time.Second) {
		return progress, nil
	}
	if forced && g.replyRetryPending(id, target.Sequence, now) {
		return progress, nil
	}
	canChoose := false
	threadFollowup := false
	if !forced && policy.Participate && settings.Autonomous {
		// Cooldown suppresses a reply for now, not the underlying messages. Keep
		// them pending so they can be judged once the cooldown expires.
		threadFollowup = sameThreadFollowupPending(id, events, progress.DecidedThrough, settings.ThreadFollowupWindowSeconds)
		if now.Sub(progress.LastReplied) < time.Duration(settings.CooldownSeconds)*time.Second {
			return progress, nil
		}
		count, countErr := g.persistence.AutonomousTurnsLastHour(ctx, id, now)
		if countErr != nil {
			return progress, countErr
		}
		if autonomousReplyLimitReached(settings.MaxRepliesPerHour, count) {
			return progress, nil
		}
		canChoose = true
	}
	if canChoose {
		// Claim this model decision durably. If the provider returns malformed
		// arguments, the cursor remains pending but retries respect the configured
		// interval instead of issuing the same request every few seconds.
		progress.LastDecided = now
		if err := g.persistence.SaveGroupDecisionProgress(ctx, id, progress); err != nil {
			return progress, err
		}
		var err error
		target, outcome, err = g.chooseParticipation(ctx, o, id, events, progress.DecidedThrough)
		if err != nil {
			return progress, err
		}
	}
	if forced {
		outcome = participationOutcome{Participate: true, Action: "answer", MaxSegments: 3, ReplyTo: true}
	}
	if !forced && threadFollowup && (outcome.Action == "react" || outcome.Action == "join") {
		outcome.MaxSegments = 1
	}
	if err := g.logGroupTurn(ctx, fmt.Sprintf("group-decision:%d:%d", id, events[len(events)-1].Sequence), id, target.UserID, "group_participation_decision", map[string]any{"target_sequence": target.Sequence, "outcome": outcome, "frequency_check": "passed", "trigger": "autonomous"}); err != nil {
		return progress, err
	}
	participate := outcome.Participate
	if participate && target.Role == "user" && !forced {
		if !g.tryStartGroupReply(id, target.UserID) {
			return progress, nil
		}
		defer func() {
			g.mu.Lock()
			delete(g.memberBusy, [2]int64{id, target.UserID})
			g.replyActive[id]--
			g.mu.Unlock()
		}()
	}
	previousCursor := progress.DecidedThrough
	progress.DecidedThrough = events[len(events)-1].Sequence
	// Persist the claim before sending: a reconnect cannot replay an uncertain send.
	if err := g.persistence.SaveGroupDecisionProgress(ctx, id, progress); err != nil {
		return progress, err
	}
	if participate && target.Role == "user" {
		replyStarted := time.Now()
		attempted, replyErr := g.reply(ctx, conn, id, target, events, history, forced, outcome)
		if forced {
			g.recordReplyAttempt(id, target.Sequence, !attempted && replyErr != nil, now.Add(time.Since(replyStarted)))
		}
		if attempted {
			stored, progressErr := g.persistence.GroupProgress(context.WithoutCancel(ctx), id)
			replyErr = errors.Join(replyErr, progressErr)
			if progressErr == nil {
				progress.LastReplied = stored.LastReplied
			}
		} else if replyErr != nil {
			progress.DecidedThrough = previousCursor
		}
		saveErr := g.persistence.SaveGroupDecisionProgress(context.WithoutCancel(ctx), id, progress)
		if replyErr != nil || saveErr != nil {
			return progress, errors.Join(replyErr, saveErr)
		}
	}
	return progress, nil
}

func sameThreadFollowupEligible(id int64, events []storage.GroupEvent, target storage.GroupEvent, windowSeconds int) bool {
	if windowSeconds <= 0 || target.Role != "user" {
		return false
	}
	view := buildParticipationViewWithWindow(id, events, time.Duration(windowSeconds)*time.Second)
	if view.BotRecentTurn == nil || !view.BotRecentTurn.SameThreadFollowupAvailable {
		return false
	}
	for _, message := range view.RecentMessages {
		if message.Sequence == target.Sequence {
			return message.FollowsBotThread
		}
	}
	return false
}

func sameThreadFollowupPending(id int64, events []storage.GroupEvent, decidedThrough int64, windowSeconds int) bool {
	if windowSeconds <= 0 {
		return false
	}
	view := buildParticipationViewWithWindow(id, events, time.Duration(windowSeconds)*time.Second)
	if view.BotRecentTurn == nil || !view.BotRecentTurn.SameThreadFollowupAvailable {
		return false
	}
	for _, message := range view.RecentMessages {
		if message.Role == "user" && message.Sequence > decidedThrough && message.FollowsBotThread {
			return true
		}
	}
	return false
}

func autonomousReplyLimitReached(maxRepliesPerHour, recentReplies int) bool {
	return maxRepliesPerHour > 0 && recentReplies >= maxRepliesPerHour
}

func countAutonomousGroupReplies(events []storage.GroupEvent, ownIDs map[int64]bool, now time.Time) int {
	count := 0
	for i := 0; i < len(events); i++ {
		if events[i].Role != "assistant" {
			continue
		}
		end := i
		for end+1 < len(events) && events[end+1].Role == "assistant" {
			end++
		}
		if now.Sub(events[end].At) >= time.Hour || groupReplyWasAddressed(events, i, ownIDs) {
			i = end
			continue
		}
		count++
		i = end
	}
	return count
}

func groupReplyWasAddressed(events []storage.GroupEvent, assistantStart int, ownIDs map[int64]bool) bool {
	for i := assistantStart - 1; i >= 0; i-- {
		event := events[i]
		if event.Role != "user" {
			continue
		}
		if ownIDs[event.ReplyTo] {
			return true
		}
		for _, uid := range event.Mentions {
			if event.SelfID != 0 && uid == event.SelfID {
				return true
			}
		}
		return false
	}
	return false
}
