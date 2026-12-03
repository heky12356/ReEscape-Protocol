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
	"project-yume/internal/memory"
	"project-yume/internal/model"
	"project-yume/internal/service"
	"project-yume/internal/state"
	"project-yume/internal/storage"
	"project-yume/internal/utils"

	"github.com/gorilla/websocket"
	openai "github.com/sashabaranov/go-openai"
)

// Observation is a synchronous SQLite append; all model work happens elsewhere.
type GroupChatManager struct {
	persistence  *storage.Persistence
	runtime      *agent.RuntimeHandle
	events       eventlog.Store
	orchestrator func() *llm.Orchestrator
	mu           sync.Mutex
	hydrated     map[int64]bool
	busy         map[int64]bool
	attempts     map[int64]time.Time
}

func NewGroupChatManager(p *storage.Persistence, r *agent.RuntimeHandle, events eventlog.Store) *GroupChatManager {
	return &GroupChatManager{persistence: p, runtime: r, events: events, hydrated: map[int64]bool{}, busy: map[int64]bool{}, attempts: map[int64]time.Time{}}
}

func groupEventMessage(e storage.GroupEvent) openai.ChatCompletionMessage {
	e.RawEvent = nil // The original protocol payload remains in SQLite, outside prompts.
	if e.Role == "assistant" {
		return openai.ChatCompletionMessage{Role: "assistant", Content: e.Text}
	}
	data, _ := json.Marshal(e)
	return openai.ChatCompletionMessage{Role: "user", Content: "【群消息：原始观察资料】\n" + string(data)}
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
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var pending sync.WaitGroup
	defer pending.Wait()
	slots := make(chan struct{}, 3)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, policy := range config.GetConfig().GroupChat.Groups {
				if !policy.Observe {
					continue
				}
				g.mu.Lock()
				if g.busy[policy.ID] || time.Since(g.attempts[policy.ID]) < 3*time.Second {
					g.mu.Unlock()
					continue
				}
				select {
				case slots <- struct{}{}:
					g.busy[policy.ID] = true
					g.attempts[policy.ID] = time.Now()
				default:
					g.mu.Unlock()
					continue
				}
				g.mu.Unlock()
				pending.Add(1)
				go func(id int64) {
					defer pending.Done()
					defer func() { <-slots; g.mu.Lock(); g.busy[id] = false; g.mu.Unlock() }()
					if err := g.process(ctx, conn, id); err != nil && ctx.Err() == nil {
						utils.Warn("group %d background processing: %v", id, err)
					}
				}(policy.ID)
			}
		}
	}
}

func (g *GroupChatManager) process(ctx context.Context, conn *websocket.Conn, id int64) error {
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
	sid := state.GroupSessionID(id)
	o := llm.NewDefaultOrchestrator()
	if g.orchestrator != nil {
		o = g.orchestrator()
	}
	now := time.Now()
	// Decision and learning have independent outcomes; one model failure must not
	// discard observation or prevent the other background task.
	progress, decisionErr := g.decideReply(ctx, conn, o, id, events, history, progress, now)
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
	if cfg.EnableStyleLearning && settings.LearningEnabled && policy.Learn && len(batch) > 0 && (len(batch) >= batchLimit || progress.LastLearned.IsZero() || now.Sub(progress.LastLearned) >= time.Duration(settings.LearnIntervalSeconds)*time.Second) {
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
		if err = service.AnalyzeGroupExpressions(ctx, o, id, batch); err != nil {
			return errors.Join(decisionErr, err)
		}
		progress.LearnedThrough = originals[len(originals)-1].Sequence
		progress.LastLearned = time.Now()
		if err = g.persistence.SaveGroupProgress(ctx, id, progress); err != nil {
			return err
		}
	}
	// Silent groups use the same threshold-based context compression as replies.
	runtime := g.runtime.Get()
	if runtime != nil {
		last := events[len(events)-1]
		turn := agent.NewTurnContext(agent.TurnInput{SessionID: sid, TurnID: fmt.Sprintf("group-context:%d", last.Sequence), UserID: last.UserID, GroupID: id, ChatType: 0, Message: groupEventMessage(last).Content, HistorySnapshot: history})
		if err = runtime.CompactObservedContext(ctx, turn); err != nil {
			return err
		}
	}
	return errors.Join(decisionErr, state.GetManager().Flush())
}

func (g *GroupChatManager) chooseParticipation(ctx context.Context, o *llm.Orchestrator, id int64, events []storage.GroupEvent) (storage.GroupEvent, bool, error) {
	recent := events[max(0, len(events)-24):]
	bounded := make([]storage.GroupEvent, len(recent))
	copy(bounded, recent)
	for i := range bounded {
		r := []rune(bounded[i].Text)
		bounded[i].Text = string(r[:min(300, len(r))])
		bounded[i].Parts = nil
		bounded[i].RawEvent = nil
	}

	definition := openai.Tool{Type: openai.ToolTypeFunction, Function: &openai.FunctionDefinition{Name: "choose_group_participation", Description: "决定继续观察或参与当前群话题；参与时选择真实群消息 sequence。该工具不直接发言。", Parameters: json.RawMessage(`{"type":"object","properties":{"participate":{"type":"boolean"},"target_sequence":{"type":"integer"},"reason":{"type":"string"}},"required":["participate","target_sequence","reason"],"additionalProperties":false}`)}}
	ctx, cancel := context.WithTimeout(llm.WithRequestScope(ctx, state.GroupSessionID(id), utils.NewRequestID("group-decision")), 15*time.Second)
	defer cancel()
	request, err := groupParticipationRequest(id, bounded, definition)
	if err != nil {
		return storage.GroupEvent{}, false, err
	}
	result, err := o.Complete(ctx, llm.TaskPlanner, request)
	if err != nil {
		return storage.GroupEvent{}, false, err
	}
	if len(result.Response.Choices) == 0 {
		return storage.GroupEvent{}, false, fmt.Errorf("empty participation response")
	}
	calls := result.Response.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Name != "choose_group_participation" {
		return storage.GroupEvent{}, false, fmt.Errorf("participation tool call required")
	}
	var decision struct {
		Participate bool   `json:"participate"`
		Target      int64  `json:"target_sequence"`
		Reason      string `json:"reason"`
	}
	if err = json.Unmarshal([]byte(calls[0].Function.Arguments), &decision); err != nil {
		return storage.GroupEvent{}, false, err
	}
	if !decision.Participate {
		return storage.GroupEvent{}, false, nil
	}
	for _, event := range recent {
		if event.Sequence == decision.Target && event.Role == "user" {
			return event, true, nil
		}
	}
	return storage.GroupEvent{}, false, fmt.Errorf("invalid participation target")
}

func (g *GroupChatManager) reply(ctx context.Context, conn *websocket.Conn, id int64, target storage.GroupEvent, history []openai.ChatCompletionMessage, forced bool) (bool, error) {
	policy, allowed := config.GetConfig().GroupChat.Policy(id)
	if !allowed || !policy.Observe {
		return false, nil
	}
	runtime := g.runtime.Get()
	if runtime == nil {
		return false, fmt.Errorf("group reply runtime unavailable")
	}
	turnID := utils.NewRequestID("group-reply")
	sid := state.GroupSessionID(id)
	turn := agent.NewTurnContext(agent.TurnInput{RequestID: turnID, TurnID: turnID, SessionID: sid, UserID: target.UserID, GroupID: id, ChatType: 0, Message: groupEventMessage(target).Content, ReferenceTime: time.Now(), HistorySnapshot: history})
	result, err := runtime.RunTurn(ctx, turn)
	if len(result.Events) > 0 && g.events != nil {
		err = errors.Join(err, g.events.Append(ctx, result.Events...))
	}
	if err != nil {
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
	delivery := service.DeliverTurnReply(ctx, conn, service.DeliveryRequest{GroupID: id, UserID: target.UserID, SessionID: sid, TurnID: turnID, Reply: result.FinalReply.Content, EventStore: g.events})
	var deliveryEventErr error
	if g.events != nil {
		deliveryEventErr = g.events.Append(context.WithoutCancel(ctx), deliveryEvents(delivery, target.UserID)...)
	}
	if delivery.DeliveredCount == 0 {
		return true, errors.Join(deliveryEventErr, fmt.Errorf("group delivery failed: %s", delivery.Error))
	}
	// Only confirmed actual sends become assistant history or feedback targets.
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, item := range delivery.Items {
		if item.Status != service.DeliveryDelivered {
			continue
		}
		event := storage.GroupEvent{GroupID: id, MessageID: item.MessageID, UserID: target.SelfID, Role: "assistant", At: item.DeliveredAt, Text: item.Content}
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

func (g *GroupChatManager) decideReply(ctx context.Context, conn *websocket.Conn, o *llm.Orchestrator, id int64, events []storage.GroupEvent, history []openai.ChatCompletionMessage, progress storage.GroupProgress, now time.Time) (storage.GroupProgress, error) {
	settings := config.GetConfig().GroupChat
	policy, ok := settings.Policy(id)
	if !ok || !policy.Observe {
		return progress, nil
	}
	var target storage.GroupEvent
	forced := false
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
	participate := forced
	if !forced && policy.Participate && settings.Autonomous && now.Sub(progress.LastReplied) >= time.Duration(settings.CooldownSeconds)*time.Second {
		count := 0
		for _, e := range events {
			if e.Role == "assistant" && now.Sub(e.At) < time.Hour {
				count++
			}
		}
		if count < settings.MaxRepliesPerHour {
			var err error
			target, participate, err = g.chooseParticipation(ctx, o, id, events)
			if err != nil {
				return progress, err
			}
		}
	}
	previousCursor := progress.DecidedThrough
	progress.DecidedThrough = events[len(events)-1].Sequence
	progress.LastDecided = now
	// Persist the claim before sending: a reconnect cannot replay an uncertain send.
	if err := g.persistence.SaveGroupProgress(ctx, id, progress); err != nil {
		return progress, err
	}
	if participate && target.Role == "user" {
		attempted, replyErr := g.reply(ctx, conn, id, target, history, forced)
		if attempted {
			progress.LastReplied = time.Now()
		} else if replyErr != nil {
			progress.DecidedThrough = previousCursor
		}
		saveErr := g.persistence.SaveGroupProgress(context.WithoutCancel(ctx), id, progress)
		if replyErr != nil || saveErr != nil {
			return progress, errors.Join(replyErr, saveErr)
		}
	}
	return progress, nil
}
