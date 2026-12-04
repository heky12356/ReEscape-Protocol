package state

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sashabaranov/go-openai"

	"project-yume/internal/domain/intent"
	"project-yume/internal/domain/openloop"
	"project-yume/internal/storage"
)

// BotState 机器人状态枚举
type BotState int

const (
	// 空闲状态
	StateIdle BotState = iota
	StateNeedComfort
	// 需求情感状态
	StateNeedEncourage
	// 长对话状态
	StateLongChat
	// 随机状态
	StatePerfunctory
	// 忙碌状态
	StateBusy
)

// Session 保存单个用户/会话的运行态。
type Session struct {
	ID                         string                         `json:"id"`
	UserID                     int64                          `json:"user_id"`
	GroupID                    int64                          `json:"group_id"`
	ChatType                   int                            `json:"chat_type"`
	CurrentState               BotState                       `json:"current_state"`
	Flags                      map[string]bool                `json:"flags"`
	Counters                   map[string]int                 `json:"counters"`
	LastReply                  time.Time                      `json:"last_reply"`
	LastReplyMode              string                         `json:"last_reply_mode,omitempty"`
	LastUserMessageAt          time.Time                      `json:"last_user_message_at,omitempty"`
	LastAssistantMessageAt     time.Time                      `json:"last_assistant_message_at,omitempty"`
	LastInteractionAt          time.Time                      `json:"last_interaction_at,omitempty"`
	LastProactiveAt            time.Time                      `json:"last_proactive_at,omitempty"`
	NextScheduledAt            time.Time                      `json:"next_scheduled_at,omitempty"`
	PendingUserTurnAt          time.Time                      `json:"pending_user_turn_at,omitempty"`
	UserTurnInFlight           bool                           `json:"user_turn_in_flight,omitempty"`
	ProactiveTurnInFlight      bool                           `json:"proactive_turn_in_flight,omitempty"`
	ProactiveClaimedAt         time.Time                      `json:"proactive_claimed_at,omitempty"`
	ProactiveClaimedUntil      time.Time                      `json:"proactive_claimed_until,omitempty"`
	ProactiveScheduleSummary   string                         `json:"proactive_schedule_summary,omitempty"`
	ProactiveScheduleIntentID  string                         `json:"proactive_schedule_intent_id,omitempty"`
	ProactiveScheduleReason    string                         `json:"proactive_schedule_reason,omitempty"`
	ProactiveScheduleMeta      map[string]any                 `json:"proactive_schedule_meta,omitempty"`
	ProactiveScheduleUpdatedAt time.Time                      `json:"proactive_schedule_updated_at,omitempty"`
	ProactiveScheduleUpdatedBy string                         `json:"proactive_schedule_updated_by,omitempty"`
	ProactiveScheduleManual    bool                           `json:"proactive_schedule_manual,omitempty"`
	Conversation               []openai.ChatCompletionMessage `json:"conversation"`
	Summary                    string                         `json:"summary"`
	WorkingContext             WorkingContext                 `json:"working_context"`
	ActiveTopics               []string                       `json:"active_topics"`
	DialogueState              DialogueState                  `json:"dialogue_state"`
	InterruptedReply           *InterruptedReply              `json:"interrupted_reply,omitempty"`
	LastUpdated                time.Time                      `json:"last_updated"`
}

type InterruptedReply struct {
	ID                  string    `json:"id"`
	SourceTurnID        string    `json:"source_turn_id"`
	SessionID           string    `json:"session_id"`
	DeliveredSegments   []string  `json:"delivered_segments,omitempty"`
	UndeliveredSegments []string  `json:"undelivered_segments,omitempty"`
	Summary             string    `json:"summary,omitempty"`
	Status              string    `json:"status"`
	CreatedAt           time.Time `json:"created_at"`
	ExpiresAt           time.Time `json:"expires_at"`
}

type ActiveDelivery struct {
	DeliveryID string
	TurnID     string
	Cancel     context.CancelFunc
	Done       chan struct{}
	Committed  bool
	StartedAt  time.Time
}

// DialogueState 保存最近一轮结构化对话判断，用于影响后续回复。
type DialogueState struct {
	Emotion          string    `json:"emotion,omitempty"`
	Intention        string    `json:"intention,omitempty"`
	ReplyExpectation string    `json:"reply_expectation,omitempty"`
	TurnStatus       string    `json:"turn_status,omitempty"`
	SupportStrategy  string    `json:"support_strategy,omitempty"`
	Topic            string    `json:"topic,omitempty"`
	UserNeed         string    `json:"user_need,omitempty"`
	Confidence       float64   `json:"confidence,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// SessionStorage 会话存储。
type SessionStorage struct {
	Sessions  map[string]*Session          `json:"sessions"`
	OpenLoops map[string]openloop.OpenLoop `json:"open_loops,omitempty"`
	Intents   map[string]intent.Intent     `json:"intents,omitempty"`
}

type legacyConversationData struct {
	UserID       int64                          `json:"user_id"`
	Conversation []openai.ChatCompletionMessage `json:"conversation"`
	LastUpdated  time.Time                      `json:"last_updated"`
}

type legacyConversationStorage struct {
	Conversations map[int64]*legacyConversationData `json:"conversations"`
}

// StateManager 状态管理器
type StateManager struct {
	flushMu          sync.Mutex
	mu               sync.RWMutex
	sessions         map[string]*Session
	openLoops        map[string]openloop.OpenLoop
	intents          map[string]intent.Intent
	activeDeliveries map[string]*ActiveDelivery
	userTurnControls sync.Map // map[string]*userTurnControl; never persisted
	store            storage.SnapshotStore
	dirty            storage.DirtyMarker
}

var manager *StateManager

const SnapshotName = "memory/conversation_history.json"
const FlushTaskName = "sessions"

// 初始化
func init() {
	manager = &StateManager{
		sessions:         make(map[string]*Session),
		openLoops:        make(map[string]openloop.OpenLoop),
		intents:          make(map[string]intent.Intent),
		activeDeliveries: make(map[string]*ActiveDelivery),
	}
}

// GetManager 获取状态管理器实例
func GetManager() *StateManager {
	return manager
}

// BuildSessionID 为私聊/群聊用户构造稳定的 session id。
func BuildSessionID(userID, groupID int64, chatType int) string {
	if chatType == 0 {
		return GroupSessionID(groupID)
	}
	return PrivateSessionID(userID)
}

// PrivateSessionID 返回私聊会话 id。
func PrivateSessionID(userID int64) string {
	return fmt.Sprintf("private:%d", userID)
}

// EnsureSession 确保会话存在，并补齐元信息。
func (sm *StateManager) EnsureSession(sessionID string, userID, groupID int64, chatType int) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.ensureSessionLocked(sessionID, userID, groupID, chatType)
}

// BeginActiveDelivery starts the single delivery allowed for a session. An
// existing delivery is cancelled so a newer turn can take ownership.
func (sm *StateManager) BeginActiveDelivery(parent context.Context, sessionID, deliveryID, turnID string) (context.Context, context.CancelFunc, bool) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	sm.mu.Lock()
	if sm.activeDeliveries == nil {
		sm.activeDeliveries = make(map[string]*ActiveDelivery)
	}
	replaced := false
	if previous := sm.activeDeliveries[sessionID]; previous != nil {
		previous.Cancel()
		replaced = true
	}
	done := make(chan struct{})
	sm.activeDeliveries[sessionID] = &ActiveDelivery{DeliveryID: deliveryID, TurnID: turnID, Cancel: cancel, Done: done, StartedAt: time.Now()}
	sm.mu.Unlock()
	return ctx, cancel, replaced
}

func (sm *StateManager) MarkDeliveryCommitted(sessionID, deliveryID string) {
	sm.mu.Lock()
	if active := sm.activeDeliveries[sessionID]; active != nil && (deliveryID == "" || active.DeliveryID == deliveryID) {
		active.Committed = true
	}
	sm.mu.Unlock()
}

func (sm *StateManager) CancelActiveDelivery(sessionID string) bool {
	sm.mu.Lock()
	active := sm.activeDeliveries[sessionID]
	sm.mu.Unlock()
	if active == nil {
		return false
	}
	active.Cancel()
	return true
}

func (sm *StateManager) GetActiveDelivery(sessionID string) *ActiveDelivery {
	sm.mu.RLock()
	active := sm.activeDeliveries[sessionID]
	if active == nil {
		sm.mu.RUnlock()
		return nil
	}
	copy := *active
	sm.mu.RUnlock()
	return &copy
}

func (sm *StateManager) EndActiveDelivery(sessionID, deliveryID string) {
	sm.mu.Lock()
	active := sm.activeDeliveries[sessionID]
	if active != nil && (deliveryID == "" || active.DeliveryID == deliveryID) {
		delete(sm.activeDeliveries, sessionID)
		close(active.Done)
	}
	sm.mu.Unlock()
}

func (sm *StateManager) SetInterruptedReply(sessionID string, interrupted InterruptedReply) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	interrupted.SessionID = sessionID
	if interrupted.ID == "" {
		interrupted.ID = fmt.Sprintf("interrupted-%d", time.Now().UnixNano())
	}
	if interrupted.CreatedAt.IsZero() {
		interrupted.CreatedAt = time.Now()
	}
	if interrupted.ExpiresAt.IsZero() {
		interrupted.ExpiresAt = interrupted.CreatedAt.Add(30 * time.Minute)
	}
	if interrupted.Status == "" {
		interrupted.Status = "pending"
	}
	session.InterruptedReply = &interrupted
	session.LastUpdated = time.Now()
	sm.mu.Unlock()
	sm.markDirty()
}

func (sm *StateManager) GetInterruptedReply(sessionID string) *InterruptedReply {
	sm.mu.Lock()
	session := sm.sessions[sessionID]
	if session == nil || session.InterruptedReply == nil {
		sm.mu.Unlock()
		return nil
	}
	if !session.InterruptedReply.ExpiresAt.IsZero() && time.Now().After(session.InterruptedReply.ExpiresAt) {
		session.InterruptedReply.Status = "expired"
		result := *session.InterruptedReply
		sm.mu.Unlock()
		sm.markDirty()
		return &result
	}
	result := *session.InterruptedReply
	result.DeliveredSegments = append([]string(nil), session.InterruptedReply.DeliveredSegments...)
	result.UndeliveredSegments = append([]string(nil), session.InterruptedReply.UndeliveredSegments...)
	sm.mu.Unlock()
	return &result
}

func (sm *StateManager) ClearInterruptedReply(sessionID string, status string) {
	sm.mu.Lock()
	session := sm.sessions[sessionID]
	if session == nil || session.InterruptedReply == nil {
		sm.mu.Unlock()
		return
	}
	if status == "" {
		session.InterruptedReply = nil
	} else {
		session.InterruptedReply.Status = status
	}
	session.LastUpdated = time.Now()
	sm.mu.Unlock()
	sm.markDirty()
}

// SetState 设置当前状态
func (sm *StateManager) SetState(sessionID string, state BotState) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.CurrentState = state
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

// GetState 获取当前状态
func (sm *StateManager) GetState(sessionID string) BotState {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return StateIdle
	}
	return session.CurrentState
}

func (sm *StateManager) IncrementCounter(sessionID, key string) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.Counters[key]++
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) GetCounter(sessionID, key string) int {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return 0
	}
	return session.Counters[key]
}

func (sm *StateManager) UpdateLastReply(sessionID string) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	now := time.Now()
	session.LastReply = now
	session.LastUpdated = now
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) UpdateLastReplyMode(sessionID, mode string) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.LastReplyMode = mode
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) RecordUserTurn(sessionID string, msg openai.ChatCompletionMessage, at time.Time) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.Conversation = append(session.Conversation, msg)
	refreshSessionDerivedMemory(session)
	if at.IsZero() {
		at = time.Now()
	}
	session.LastUserMessageAt = at
	session.LastInteractionAt = at
	session.LastUpdated = at
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) RecordAssistantTurn(sessionID, content string, at time.Time, proactive bool) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	if trimmed := strings.TrimSpace(content); trimmed != "" {
		session.Conversation = append(session.Conversation, openai.ChatCompletionMessage{
			Role:    "assistant",
			Content: trimmed,
		})
		refreshSessionDerivedMemory(session)
	}
	if at.IsZero() {
		at = time.Now()
	}
	session.LastAssistantMessageAt = at
	session.LastReply = at
	session.LastInteractionAt = at
	if proactive {
		session.LastProactiveAt = at
	}
	session.LastUpdated = at
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) MarkPendingUserTurn(sessionID string, at time.Time) {
	sm.ReceiveUserMessage(sessionID, "", at)
}

func (sm *StateManager) BeginUserTurn(sessionID string, at time.Time) {
	sm.BeginUserTurnRevision(sessionID, 0, at)
}

func (sm *StateManager) EndUserTurn(sessionID string, at time.Time) {
	sm.EndUserTurnRevision(sessionID, 0, at)
}

func (sm *StateManager) HasPendingOrRunningUserTurn(sessionID string) bool {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	return hasPendingOrRunningUserTurnLocked(session)
}

func (sm *StateManager) TryClaimProactiveTurn(sessionID string, now time.Time, lease time.Duration) (bool, time.Time) {
	return sm.TryClaimProactiveTurnWithUserGate(sessionID, now, lease, true, 0)
}

func (sm *StateManager) TryClaimProactiveTurnWithUserGate(sessionID string, now time.Time, lease time.Duration, skipOnUserTurn bool, userGrace time.Duration) (bool, time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	if lease <= 0 {
		lease = 2 * time.Minute
	}

	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	next := session.NextScheduledAt
	if next.IsZero() || now.Before(next) {
		sm.mu.Unlock()
		return false, next
	}
	if skipOnUserTurn && !isSessionIdleForProactiveLocked(session, now, userGrace) {
		sm.mu.Unlock()
		return false, next
	}
	if session.ProactiveTurnInFlight && (session.ProactiveClaimedUntil.IsZero() || now.Before(session.ProactiveClaimedUntil)) {
		sm.mu.Unlock()
		return false, next
	}

	session.ProactiveTurnInFlight = true
	session.ProactiveClaimedAt = now
	session.ProactiveClaimedUntil = now.Add(lease)
	session.LastUpdated = now
	sm.mu.Unlock()

	sm.markDirty()
	return true, next
}

// TryClaimProactiveTurnForIntent claims the execution lease for an already due
// Intent without requiring the legacy schedule index to be populated.
func (sm *StateManager) TryClaimProactiveTurnForIntent(sessionID string, now time.Time, lease time.Duration, skipOnUserTurn bool, userGrace time.Duration) bool {
	if now.IsZero() {
		now = time.Now()
	}
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	if skipOnUserTurn && !isSessionIdleForProactiveLocked(session, now, userGrace) {
		sm.mu.Unlock()
		return false
	}
	if session.ProactiveTurnInFlight && (session.ProactiveClaimedUntil.IsZero() || now.Before(session.ProactiveClaimedUntil)) {
		sm.mu.Unlock()
		return false
	}
	session.ProactiveTurnInFlight = true
	session.ProactiveClaimedAt = now
	session.ProactiveClaimedUntil = now.Add(lease)
	session.LastUpdated = now
	sm.mu.Unlock()
	sm.markDirty()
	return true
}

func (sm *StateManager) HasActiveProactiveClaim(sessionID string, now time.Time) bool {
	if now.IsZero() {
		now = time.Now()
	}

	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil || !session.ProactiveTurnInFlight {
		return false
	}
	return session.ProactiveClaimedUntil.IsZero() || now.Before(session.ProactiveClaimedUntil)
}

func (sm *StateManager) ReleaseProactiveClaim(sessionID string) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	clearProactiveClaimLocked(session)
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) CompleteProactiveTurn(sessionID string, sentAt time.Time) {
	if sentAt.IsZero() {
		sentAt = time.Now()
	}

	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	clearProactiveClaimLocked(session)
	session.LastProactiveAt = sentAt
	session.LastUpdated = sentAt
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) IsSessionIdleForProactive(sessionID string, now time.Time) bool {
	return sm.IsSessionIdleForProactiveWithGrace(sessionID, now, 0)
}

func (sm *StateManager) IsSessionIdleForProactiveWithGrace(sessionID string, now time.Time, userGrace time.Duration) bool {
	if now.IsZero() {
		now = time.Now()
	}

	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	return isSessionIdleForProactiveLocked(session, now, userGrace)
}

func (sm *StateManager) SetNextScheduledAt(sessionID string, at time.Time) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	now := time.Now()
	session.NextScheduledAt = at
	session.ProactiveScheduleSummary = ""
	session.ProactiveScheduleIntentID = ""
	session.ProactiveScheduleReason = "automatic_reschedule"
	session.ProactiveScheduleMeta = nil
	session.ProactiveScheduleManual = false
	session.ProactiveScheduleUpdatedAt = now
	session.ProactiveScheduleUpdatedBy = "scheduler"
	session.LastUpdated = now
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) GetNextScheduledAt(sessionID string) time.Time {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return time.Time{}
	}
	return session.NextScheduledAt
}

func (sm *StateManager) GetProactiveSchedule(sessionID string) ProactiveSchedule {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return ProactiveSchedule{SessionID: sessionID}
	}
	return ProactiveSchedule{
		SessionID:         sessionID,
		NextScheduledAt:   session.NextScheduledAt,
		LastProactiveAt:   session.LastProactiveAt,
		LastInteractionAt: session.LastInteractionAt,
		Summary:           session.ProactiveScheduleSummary,
		IntentID:          session.ProactiveScheduleIntentID,
		Reason:            session.ProactiveScheduleReason,
		Meta:              cloneScheduleMeta(session.ProactiveScheduleMeta),
		Manual:            session.ProactiveScheduleManual,
		UpdatedAt:         session.ProactiveScheduleUpdatedAt,
		UpdatedBy:         session.ProactiveScheduleUpdatedBy,
	}
}

func (sm *StateManager) SetProactiveSchedule(sessionID string, schedule ProactiveSchedule) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	updatedAt := schedule.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now()
	}
	session.NextScheduledAt = schedule.NextScheduledAt
	session.ProactiveScheduleSummary = normalizeScheduleSummary(schedule.Summary)
	session.ProactiveScheduleIntentID = strings.TrimSpace(schedule.IntentID)
	session.ProactiveScheduleReason = strings.TrimSpace(schedule.Reason)
	session.ProactiveScheduleMeta = normalizeScheduleMeta(schedule.Meta)
	session.ProactiveScheduleManual = schedule.Manual
	session.ProactiveScheduleUpdatedAt = updatedAt
	session.ProactiveScheduleUpdatedBy = strings.TrimSpace(schedule.UpdatedBy)
	session.LastUpdated = updatedAt
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) ClearProactiveSchedule(sessionID string, reason string, actor string) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	now := time.Now()
	session.NextScheduledAt = time.Time{}
	session.ProactiveScheduleSummary = "用户取消近期主动触达"
	session.ProactiveScheduleIntentID = ""
	session.ProactiveScheduleReason = strings.TrimSpace(reason)
	session.ProactiveScheduleMeta = nil
	session.ProactiveScheduleManual = true
	session.ProactiveScheduleUpdatedAt = now
	session.ProactiveScheduleUpdatedBy = strings.TrimSpace(actor)
	session.LastUpdated = now
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) GetLastInteractionAt(sessionID string) time.Time {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return time.Time{}
	}
	return session.LastInteractionAt
}

func (sm *StateManager) GetTimeSinceLastInteraction(sessionID string) time.Duration {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil || session.LastInteractionAt.IsZero() {
		return 0
	}
	return time.Since(session.LastInteractionAt)
}

func (sm *StateManager) SetDialogueState(sessionID string, dialogueState DialogueState) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	dialogueState.UpdatedAt = time.Now()
	session.DialogueState = dialogueState
	session.LastUpdated = dialogueState.UpdatedAt
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) GetDialogueState(sessionID string) DialogueState {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return DialogueState{}
	}
	return session.DialogueState
}

// GetTimeSinceLastReply 获取上次回复时间距离现在的时长
func (sm *StateManager) GetTimeSinceLastReply(sessionID string) time.Duration {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil || session.LastReply.IsZero() {
		return 0
	}
	return time.Since(session.LastReply)
}

// AddToConversation 追加对话历史。
func (sm *StateManager) AddToConversation(sessionID string, msg openai.ChatCompletionMessage) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.Conversation = append(session.Conversation, msg)
	refreshSessionDerivedMemory(session)
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

// GetConversation 获取对话历史
func (sm *StateManager) GetConversation(sessionID string) []openai.ChatCompletionMessage {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return []openai.ChatCompletionMessage{}
	}

	result := make([]openai.ChatCompletionMessage, len(session.Conversation))
	copy(result, session.Conversation)
	return result
}

// SetConversation 设置对话历史
func (sm *StateManager) SetConversation(sessionID string, conversation []openai.ChatCompletionMessage) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.Conversation = append([]openai.ChatCompletionMessage(nil), conversation...)
	session.WorkingContext = WorkingContext{Revision: session.WorkingContext.Revision + 1}
	refreshSessionDerivedMemory(session)
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

// ClearConversation 清空对话历史
func (sm *StateManager) ClearConversation(sessionID string) {
	sm.mu.Lock()
	session := sm.sessions[sessionID]
	if session != nil {
		session.Conversation = []openai.ChatCompletionMessage{}
		session.WorkingContext = WorkingContext{Revision: session.WorkingContext.Revision + 1}
		session.Summary = ""
		session.ActiveTopics = []string{}
		session.LastUpdated = time.Now()
	}
	sm.mu.Unlock()

	sm.markDirty()
}

// ClearAllSessions 清空所有会话
func (sm *StateManager) ClearAllSessions() {
	sm.userTurnControls.Range(func(key, value any) bool {
		sm.resetUserTurnControl(key.(string))
		return true
	})
	sm.mu.Lock()
	sm.sessions = make(map[string]*Session)
	sm.openLoops = make(map[string]openloop.OpenLoop)
	sm.intents = make(map[string]intent.Intent)
	sm.mu.Unlock()

	sm.markDirty()
}

// ResetCounter 重置会话内的某个计数器
func (sm *StateManager) ResetCounter(sessionID, key string) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.Counters[key] = 0
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

// SetCounter 设置会话内的计数器值
func (sm *StateManager) SetCounter(sessionID, key string, value int) {
	sm.mu.Lock()
	session := sm.ensureSessionLocked(sessionID, 0, 0, 0)
	session.Counters[key] = value
	session.LastUpdated = time.Now()
	sm.mu.Unlock()

	sm.markDirty()
}

// GetAllFlags 获取会话内所有标志状态
func (sm *StateManager) GetAllFlags(sessionID string) map[string]bool {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	result := make(map[string]bool)
	session := sm.sessions[sessionID]
	if session == nil {
		return result
	}
	for key, value := range session.Flags {
		result[key] = value
	}
	return result
}

// ResetSession 重置指定会话的所有状态。
func (sm *StateManager) ResetSession(sessionID string) {
	sm.resetUserTurnControl(sessionID)
	sm.mu.Lock()
	session := sm.sessions[sessionID]
	if session != nil {
		session.CurrentState = StateIdle
		session.Flags = make(map[string]bool)
		session.Counters = make(map[string]int)
		session.Conversation = []openai.ChatCompletionMessage{}
		session.WorkingContext = WorkingContext{Revision: session.WorkingContext.Revision + 1}
		session.Summary = ""
		session.ActiveTopics = []string{}
		session.DialogueState = DialogueState{}
		now := time.Now()
		session.LastReply = now
		session.LastReplyMode = ""
		session.LastUserMessageAt = time.Time{}
		session.LastAssistantMessageAt = now
		session.LastInteractionAt = now
		session.LastProactiveAt = time.Time{}
		session.NextScheduledAt = time.Time{}
		session.PendingUserTurnAt = time.Time{}
		session.UserTurnInFlight = false
		session.ProactiveTurnInFlight = false
		session.ProactiveClaimedAt = time.Time{}
		session.ProactiveClaimedUntil = time.Time{}
		session.ProactiveScheduleSummary = ""
		session.ProactiveScheduleIntentID = ""
		session.ProactiveScheduleReason = ""
		session.ProactiveScheduleMeta = nil
		session.ProactiveScheduleUpdatedAt = time.Time{}
		session.ProactiveScheduleUpdatedBy = ""
		session.ProactiveScheduleManual = false
		session.InterruptedReply = nil
		session.LastUpdated = now
	}
	sm.mu.Unlock()

	sm.markDirty()
}

func (sm *StateManager) ensureSessionLocked(sessionID string, userID, groupID int64, chatType int) *Session {
	session := sm.sessions[sessionID]
	if session == nil {
		now := time.Now()
		session = &Session{
			ID:                     sessionID,
			UserID:                 userID,
			GroupID:                groupID,
			ChatType:               chatType,
			CurrentState:           StateIdle,
			Flags:                  make(map[string]bool),
			Counters:               make(map[string]int),
			LastReply:              now,
			LastAssistantMessageAt: now,
			LastInteractionAt:      now,
			Conversation:           []openai.ChatCompletionMessage{},
			ActiveTopics:           []string{},
			DialogueState:          DialogueState{},
			LastUpdated:            now,
		}
		sm.sessions[sessionID] = session
		return session
	}

	if userID != 0 {
		session.UserID = userID
	}
	if groupID != 0 {
		session.GroupID = groupID
	}
	if chatType == 0 || chatType == 1 {
		session.ChatType = chatType
	}
	if session.Flags == nil {
		session.Flags = make(map[string]bool)
	}
	if session.Counters == nil {
		session.Counters = make(map[string]int)
	}
	if session.Conversation == nil {
		session.Conversation = []openai.ChatCompletionMessage{}
	}
	if session.ActiveTopics == nil {
		session.ActiveTopics = []string{}
	}
	session.ProactiveScheduleMeta = normalizeScheduleMeta(session.ProactiveScheduleMeta)
	if session.DialogueState.UpdatedAt.IsZero() && !session.LastUpdated.IsZero() {
		session.DialogueState.UpdatedAt = session.LastUpdated
	}
	if session.LastInteractionAt.IsZero() {
		switch {
		case !session.LastUserMessageAt.IsZero():
			session.LastInteractionAt = session.LastUserMessageAt
		case !session.LastAssistantMessageAt.IsZero():
			session.LastInteractionAt = session.LastAssistantMessageAt
		case !session.LastReply.IsZero():
			session.LastInteractionAt = session.LastReply
		case !session.LastUpdated.IsZero():
			session.LastInteractionAt = session.LastUpdated
		}
	}
	if session.LastAssistantMessageAt.IsZero() && !session.LastReply.IsZero() {
		session.LastAssistantMessageAt = session.LastReply
	}
	if session.LastReply.IsZero() {
		session.LastReply = time.Now()
	}
	if session.LastUpdated.IsZero() {
		session.LastUpdated = session.LastReply
	}
	if session.ID == "" {
		session.ID = sessionID
	}

	return session
}

func (sm *StateManager) ConfigurePersistence(store storage.SnapshotStore, dirty storage.DirtyMarker) error {
	sm.mu.Lock()
	sm.store = store
	sm.dirty = dirty
	sm.mu.Unlock()

	if store == nil {
		return nil
	}

	data, err := store.Load(SnapshotName)
	if err != nil {
		return fmt.Errorf("load sessions failed: %w", err)
	}
	if len(data) == 0 {
		return nil
	}

	return sm.loadSessionsFromBytes(data)
}

func (sm *StateManager) Flush() error {
	sm.flushMu.Lock()
	defer sm.flushMu.Unlock()
	sm.mu.RLock()
	store := sm.store
	snapshot := sm.snapshotLocked()
	openLoops := cloneOpenLoops(sm.openLoops)
	intents := cloneIntents(sm.intents)
	sm.mu.RUnlock()

	if store == nil {
		return nil
	}

	data, err := json.MarshalIndent(SessionStorage{Sessions: snapshot, OpenLoops: openLoops, Intents: intents}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal sessions failed: %w", err)
	}

	if err := store.Save(SnapshotName, data); err != nil {
		return fmt.Errorf("save sessions failed: %w", err)
	}

	return nil
}

func (sm *StateManager) loadSessionsFromBytes(data []byte) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("解析会话历史文件失败: %w", err)
	}

	if rawSessions, ok := envelope["sessions"]; ok {
		var storage SessionStorage
		if err := json.Unmarshal(rawSessions, &storage.Sessions); err != nil {
			return fmt.Errorf("解析会话存储失败: %w", err)
		}
		sm.mu.Lock()
		sm.sessions = storage.Sessions
		if raw, exists := envelope["open_loops"]; exists {
			_ = json.Unmarshal(raw, &sm.openLoops)
		}
		if raw, exists := envelope["intents"]; exists {
			_ = json.Unmarshal(raw, &sm.intents)
		}
		if sm.openLoops == nil {
			sm.openLoops = make(map[string]openloop.OpenLoop)
		}
		if sm.intents == nil {
			sm.intents = make(map[string]intent.Intent)
		}
		sm.normalizeSessions()
		sm.mu.Unlock()
		return nil
	}

	if rawConversations, ok := envelope["conversations"]; ok {
		var legacy legacyConversationStorage
		if err := json.Unmarshal(rawConversations, &legacy.Conversations); err != nil {
			return fmt.Errorf("解析旧版对话历史失败: %w", err)
		}
		sm.mu.Lock()
		sm.sessions = migrateLegacyConversations(legacy.Conversations)
		sm.openLoops = make(map[string]openloop.OpenLoop)
		sm.intents = make(map[string]intent.Intent)
		sm.normalizeSessions()
		sm.mu.Unlock()
		return nil
	}

	return fmt.Errorf("unknown session storage format")
}

func (sm *StateManager) normalizeSessions() {
	if sm.openLoops == nil {
		sm.openLoops = make(map[string]openloop.OpenLoop)
	}
	if sm.intents == nil {
		sm.intents = make(map[string]intent.Intent)
	}
	if sm.sessions == nil {
		sm.sessions = make(map[string]*Session)
		return
	}

	for sessionID, session := range sm.sessions {
		if session == nil {
			delete(sm.sessions, sessionID)
			continue
		}
		sm.normalizeSession(sessionID, session)
	}
	sm.recoverClaimedIntents()
	sm.migrateLegacyScheduleIntents()
}

// recoverClaimedIntents releases execution leases that were persisted while
// a process was running. A claim has no durable worker ownership, so keeping
// it after restart would make the intent permanently invisible to Scheduler.
func (sm *StateManager) recoverClaimedIntents() {
	now := time.Now()
	for id, item := range sm.intents {
		item = intent.Normalize(item)
		if item.Status != intent.StatusClaimed {
			continue
		}
		item.Status = intent.StatusPending
		item.UpdatedAt = now
		sm.intents[id] = item
	}
}

// migrateLegacyScheduleIntents upgrades manual schedule projections from
// snapshots written before Intent became the source of truth. Automatic
// scheduler wakeups are deliberately excluded because they are not business
// commitments and should not create durable intents.
func (sm *StateManager) migrateLegacyScheduleIntents() {
	for sessionID, session := range sm.sessions {
		if session == nil || session.UserID == 0 {
			continue
		}
		if !session.ProactiveScheduleManual && session.ProactiveScheduleSummary == "" {
			continue
		}
		if session.NextScheduledAt.IsZero() {
			continue
		}
		id := strings.TrimSpace(session.ProactiveScheduleIntentID)
		if id == "" {
			id = fmt.Sprintf("intent:legacy-schedule:%s", sessionID)
		}
		if existing, ok := sm.intents[id]; ok {
			session.ProactiveScheduleIntentID = existing.ID
			continue
		}
		updatedAt := session.ProactiveScheduleUpdatedAt
		if updatedAt.IsZero() {
			updatedAt = session.LastUpdated
		}
		if updatedAt.IsZero() {
			updatedAt = time.Now()
		}
		summary := strings.TrimSpace(session.ProactiveScheduleSummary)
		if summary == "" {
			summary = "兼容旧版主动触达计划"
		}
		sm.intents[id] = intent.Normalize(intent.Intent{
			ID: id, UserID: session.UserID, SessionID: sessionID,
			Kind: intent.KindProactiveContact, Summary: summary,
			Action: string(intent.KindProactiveContact), DueAt: session.NextScheduledAt,
			Status: intent.StatusPending, Source: "legacy_schedule",
			CreatedAt: updatedAt, UpdatedAt: updatedAt,
		})
		session.ProactiveScheduleIntentID = id
	}
}

func (sm *StateManager) normalizeSession(sessionID string, session *Session) {
	if session.ID == "" {
		session.ID = sessionID
	}
	if session.Flags == nil {
		session.Flags = make(map[string]bool)
	}
	if session.Counters == nil {
		session.Counters = make(map[string]int)
	}
	if session.Conversation == nil {
		session.Conversation = []openai.ChatCompletionMessage{}
	}
	if session.ActiveTopics == nil {
		session.ActiveTopics = []string{}
	}
	session.ProactiveScheduleMeta = normalizeScheduleMeta(session.ProactiveScheduleMeta)
	if session.DialogueState.UpdatedAt.IsZero() && !session.LastUpdated.IsZero() {
		session.DialogueState.UpdatedAt = session.LastUpdated
	}
	if session.LastInteractionAt.IsZero() {
		switch {
		case !session.LastUserMessageAt.IsZero():
			session.LastInteractionAt = session.LastUserMessageAt
		case !session.LastAssistantMessageAt.IsZero():
			session.LastInteractionAt = session.LastAssistantMessageAt
		case !session.LastReply.IsZero():
			session.LastInteractionAt = session.LastReply
		case !session.LastUpdated.IsZero():
			session.LastInteractionAt = session.LastUpdated
		}
	}
	if session.LastAssistantMessageAt.IsZero() && !session.LastReply.IsZero() {
		session.LastAssistantMessageAt = session.LastReply
	}
	if session.LastReply.IsZero() {
		if session.LastUpdated.IsZero() {
			session.LastReply = time.Now()
		} else {
			session.LastReply = session.LastUpdated
		}
	}
	if session.LastUpdated.IsZero() {
		session.LastUpdated = session.LastReply
	}
	session.UserTurnInFlight = false
	session.ProactiveTurnInFlight = false
	session.ProactiveClaimedAt = time.Time{}
	session.ProactiveClaimedUntil = time.Time{}
	if session.Summary == "" && len(session.Conversation) > 0 {
		refreshSessionDerivedMemory(session)
	}
}

func migrateLegacyConversations(conversations map[int64]*legacyConversationData) map[string]*Session {
	sessions := make(map[string]*Session, len(conversations))

	for userID, conversation := range conversations {
		if conversation == nil {
			continue
		}

		sessionID := PrivateSessionID(userID)
		lastUpdated := conversation.LastUpdated
		if lastUpdated.IsZero() {
			lastUpdated = time.Now()
		}

		sessions[sessionID] = &Session{
			ID:                     sessionID,
			UserID:                 userID,
			ChatType:               1,
			CurrentState:           StateIdle,
			Flags:                  make(map[string]bool),
			Counters:               make(map[string]int),
			LastReply:              lastUpdated,
			LastAssistantMessageAt: lastUpdated,
			LastInteractionAt:      lastUpdated,
			Conversation:           append([]openai.ChatCompletionMessage(nil), conversation.Conversation...),
			ActiveTopics:           []string{},
			LastUpdated:            lastUpdated,
		}
		refreshSessionDerivedMemory(sessions[sessionID])
	}

	return sessions
}

func (sm *StateManager) markDirty() {
	sm.mu.RLock()
	dirty := sm.dirty
	sm.mu.RUnlock()

	if dirty != nil {
		dirty.MarkDirty(FlushTaskName)
	}
}

func (sm *StateManager) snapshotLocked() map[string]*Session {
	result := make(map[string]*Session, len(sm.sessions))

	for sessionID, session := range sm.sessions {
		if session == nil {
			continue
		}
		result[sessionID] = &Session{
			ID:                         session.ID,
			UserID:                     session.UserID,
			GroupID:                    session.GroupID,
			ChatType:                   session.ChatType,
			CurrentState:               session.CurrentState,
			Flags:                      cloneBoolMap(session.Flags),
			Counters:                   cloneIntMap(session.Counters),
			LastReply:                  session.LastReply,
			LastReplyMode:              session.LastReplyMode,
			LastUserMessageAt:          session.LastUserMessageAt,
			LastAssistantMessageAt:     session.LastAssistantMessageAt,
			LastInteractionAt:          session.LastInteractionAt,
			LastProactiveAt:            session.LastProactiveAt,
			NextScheduledAt:            session.NextScheduledAt,
			PendingUserTurnAt:          session.PendingUserTurnAt,
			UserTurnInFlight:           session.UserTurnInFlight,
			ProactiveTurnInFlight:      session.ProactiveTurnInFlight,
			ProactiveClaimedAt:         session.ProactiveClaimedAt,
			ProactiveClaimedUntil:      session.ProactiveClaimedUntil,
			ProactiveScheduleSummary:   session.ProactiveScheduleSummary,
			ProactiveScheduleIntentID:  session.ProactiveScheduleIntentID,
			ProactiveScheduleReason:    session.ProactiveScheduleReason,
			ProactiveScheduleMeta:      cloneScheduleMeta(session.ProactiveScheduleMeta),
			ProactiveScheduleUpdatedAt: session.ProactiveScheduleUpdatedAt,
			ProactiveScheduleUpdatedBy: session.ProactiveScheduleUpdatedBy,
			ProactiveScheduleManual:    session.ProactiveScheduleManual,
			Conversation:               append([]openai.ChatCompletionMessage(nil), session.Conversation...),
			Summary:                    session.Summary,
			WorkingContext:             session.WorkingContext,
			ActiveTopics:               append([]string(nil), session.ActiveTopics...),
			DialogueState:              session.DialogueState,
			InterruptedReply:           cloneInterruptedReply(session.InterruptedReply),
			LastUpdated:                session.LastUpdated,
		}
	}

	return result
}

func hasPendingOrRunningUserTurnLocked(session *Session) bool {
	if session == nil {
		return false
	}
	return !session.PendingUserTurnAt.IsZero() || session.UserTurnInFlight
}

func isSessionIdleForProactiveLocked(session *Session, now time.Time, userGrace time.Duration) bool {
	if session == nil {
		return true
	}
	if hasPendingOrRunningUserTurnLocked(session) {
		return false
	}
	if userGrace > 0 && !session.LastUserMessageAt.IsZero() && now.Sub(session.LastUserMessageAt) < userGrace {
		return false
	}
	return true
}

func clearProactiveClaimLocked(session *Session) {
	session.ProactiveTurnInFlight = false
	session.ProactiveClaimedAt = time.Time{}
	session.ProactiveClaimedUntil = time.Time{}
}

func cloneBoolMap(source map[string]bool) map[string]bool {
	result := make(map[string]bool, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func cloneIntMap(source map[string]int) map[string]int {
	result := make(map[string]int, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func cloneInterruptedReply(source *InterruptedReply) *InterruptedReply {
	if source == nil {
		return nil
	}
	result := *source
	result.DeliveredSegments = append([]string(nil), source.DeliveredSegments...)
	result.UndeliveredSegments = append([]string(nil), source.UndeliveredSegments...)
	return &result
}

func cloneOpenLoops(source map[string]openloop.OpenLoop) map[string]openloop.OpenLoop {
	result := make(map[string]openloop.OpenLoop, len(source))
	for key, value := range source {
		result[key] = openloop.Normalize(value)
	}
	return result
}

func cloneIntents(source map[string]intent.Intent) map[string]intent.Intent {
	result := make(map[string]intent.Intent, len(source))
	for key, value := range source {
		value = intent.Normalize(value)
		if value.Meta != nil {
			value.Meta = cloneScheduleMeta(value.Meta)
		}
		result[key] = value
	}
	return result
}

func (sm *StateManager) GetConversationSummary(sessionID string) string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return ""
	}
	if session.WorkingContext.Summary != "" {
		return session.WorkingContext.Summary
	}
	return session.Summary
}

func (sm *StateManager) GetActiveTopics(sessionID string) []string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	session := sm.sessions[sessionID]
	if session == nil {
		return []string{}
	}
	return append([]string(nil), session.ActiveTopics...)
}

func (sm *StateManager) BuildConversationContextLayers(sessionID string, recentTurns int, summaryMaxTurns int, openLoopLimit int) ConversationContextLayers {
	sm.mu.RLock()
	session := sm.sessions[sessionID]
	if session == nil {
		sm.mu.RUnlock()
		return ConversationContextLayers{}
	}

	conversation := append([]openai.ChatCompletionMessage(nil), session.Conversation...)
	checkpoint := session.WorkingContext
	userID := session.UserID
	sm.mu.RUnlock()

	layers := buildConversationContextLayers(conversation, recentTurns, summaryMaxTurns, openLoopLimit)
	if checkpoint.Summary != "" {
		layers.RollingSummary = checkpoint.Summary
	}
	for _, item := range sm.ListOpenLoops(userID, sessionID, false) {
		duplicate := false
		for _, existing := range layers.OpenLoops {
			if existing.ID != "" && existing.ID == item.ID {
				duplicate = true
				break
			}
		}
		if !duplicate && openloop.IsActionable(item) {
			layers.OpenLoops = append(layers.OpenLoops, item)
		}
		if len(layers.OpenLoops) >= openLoopLimit {
			break
		}
	}
	return layers
}

func refreshSessionDerivedMemory(session *Session) {
	layers := buildConversationContextLayers(session.Conversation, defaultRecentTurns, defaultSummaryMaxTurn, defaultOpenLoopLimit)
	if layers.RollingSummary != "" {
		session.Summary = layers.RollingSummary
	} else {
		session.Summary = summarizeConversation(session.Conversation)
	}
	session.ActiveTopics = extractActiveTopics(session.Conversation)
}

func summarizeConversation(conversation []openai.ChatCompletionMessage) string {
	if len(conversation) == 0 {
		return ""
	}

	start := 0
	if len(conversation) > 6 {
		start = len(conversation) - 6
	}

	parts := make([]string, 0, len(conversation)-start)
	for _, msg := range conversation[start:] {
		if msg.Role == "system" {
			continue
		}

		content := strings.TrimSpace(chatMessagePlainText(msg))
		if content == "" {
			continue
		}

		parts = append(parts, fmt.Sprintf("%s:%s", summarizeRole(msg.Role), truncateRunes(content, 32)))
	}

	return strings.Join(parts, " | ")
}

func extractActiveTopics(conversation []openai.ChatCompletionMessage) []string {
	topics := make([]string, 0, 3)
	seen := make(map[string]struct{})

	for i := len(conversation) - 1; i >= 0 && len(topics) < 3; i-- {
		msg := conversation[i]
		if msg.Role != "user" {
			continue
		}

		content := strings.TrimSpace(chatMessagePlainText(msg))
		if content == "" {
			continue
		}

		topic := truncateRunes(content, 16)
		if _, ok := seen[topic]; ok {
			continue
		}
		seen[topic] = struct{}{}
		topics = append([]string{topic}, topics...)
	}

	return topics
}

func chatMessagePlainText(msg openai.ChatCompletionMessage) string {
	if strings.TrimSpace(msg.Content) != "" {
		return msg.Content
	}
	if len(msg.MultiContent) == 0 {
		return ""
	}

	parts := make([]string, 0, len(msg.MultiContent))
	for _, part := range msg.MultiContent {
		switch part.Type {
		case openai.ChatMessagePartTypeText:
			text := strings.TrimSpace(part.Text)
			if text != "" {
				parts = append(parts, text)
			}
		case openai.ChatMessagePartTypeImageURL:
			parts = append(parts, "[图片]")
		}
	}
	return strings.Join(parts, " ")
}

func summarizeRole(role string) string {
	switch role {
	case "assistant":
		return "assistant"
	case "user":
		return "user"
	default:
		return role
	}
}

func truncateRunes(input string, limit int) string {
	if limit <= 0 {
		return ""
	}

	runes := []rune(input)
	if len(runes) <= limit {
		return input
	}

	return string(runes[:limit]) + "..."
}
