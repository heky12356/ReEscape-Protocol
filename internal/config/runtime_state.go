package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

func cloneConfig(source *Config) *Config {
	if source == nil {
		return &Config{Version: 1, UpdatedAt: time.Now()}
	}
	copy := *source
	copy.AiModelAdapters = append(source.AiModelAdapters[:0:0], source.AiModelAdapters...)
	for i, rule := range copy.AiModelAdapters {
		if rule.ImageInput != nil {
			value := *rule.ImageInput
			copy.AiModelAdapters[i].ImageInput = &value
		}
	}
	copy.GroupChat.Groups = append([]GroupPolicy(nil), source.GroupChat.Groups...)
	copy.GroupChat.ExcludedUsers = append([]int64(nil), source.GroupChat.ExcludedUsers...)
	copy.GroupChat.PersonalityFields = append([]string(nil), source.GroupChat.PersonalityFields...)
	copy.ActiveHours = append([]int(nil), source.ActiveHours...)
	copy.SleepHours = append([]int(nil), source.SleepHours...)
	copy.AdminCORSOrigins = append([]string(nil), source.AdminCORSOrigins...)
	copy.SkillDirs = append([]string(nil), source.SkillDirs...)
	copy.LastReloadScopes = append([]ConfigScope(nil), source.LastReloadScopes...)
	return &copy
}

func validateConfig(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	if cfg.AiBackgroundMaxConcurrency < 0 || cfg.GroupReplyConcurrency < 0 || cfg.GroupReplyMergeWindowMs < 0 {
		return fmt.Errorf("model background and group reply limits must be >= 0")
	}
	if err := validateOneBotImages(cfg); err != nil {
		return err
	}
	if cfg.OneBotOfflineNotifyUserID < 0 {
		return fmt.Errorf("ONEBOT_OFFLINE_NOTIFY_USER_ID must be non-negative")
	}
	if err := validateOneBotForward(cfg); err != nil {
		return err
	}
	if cfg.OneBotWSURL != "" {
		if _, err := ParseOneBotWSURL(cfg.OneBotWSURL); err != nil {
			return err
		}
	}
	switch strings.ToLower(strings.TrimSpace(cfg.PersistenceBackend)) {
	case "", "file":
	case "sqlite":
	default:
		return fmt.Errorf("unsupported persistence backend %q", cfg.PersistenceBackend)
	}
	if strings.TrimSpace(cfg.SQLitePath) == "" || strings.TrimSpace(cfg.SQLiteBackupDir) == "" {
		return fmt.Errorf("sqlite path and backup directory must not be empty")
	}
	if cfg.SQLiteBusyTimeoutMs <= 0 {
		return fmt.Errorf("sqlite busy timeout must be > 0")
	}
	for _, origin := range cfg.AdminCORSOrigins {
		if strings.TrimSpace(origin) == "*" {
			return fmt.Errorf("admin CORS origins must be explicit; wildcard is not allowed")
		}
	}
	if err := ValidateGroupChatConfig(cfg.GroupChat); err != nil {
		return err
	}
	if cfg.GroupDecisionTimeoutMs <= 0 {
		return fmt.Errorf("group decision timeout must be > 0")
	}
	if cfg.BaseInterval <= 0 {
		return fmt.Errorf("base interval must be > 0")
	}
	if cfg.RandomFactor < 0 || cfg.RandomFactor > 1 {
		return fmt.Errorf("random factor must be in [0,1]")
	}
	if cfg.ProactiveClaimLeaseMs <= 0 || cfg.ProactiveUserMessageGraceMs < 0 {
		return fmt.Errorf("proactive claim timing is invalid")
	}
	if cfg.MessageAggregateIdleWindowMs <= 0 || cfg.MessageAggregateMaxWindowMs < cfg.MessageAggregateIdleWindowMs || cfg.MessageAggregateMaxMessages <= 0 {
		return fmt.Errorf("message aggregation configuration is invalid")
	}
	if cfg.ContextRecentTurns <= 0 || cfg.ContextSummaryMaxTurns <= 0 || cfg.ContextOpenLoopLimit <= 0 {
		return fmt.Errorf("context limits must be > 0")
	}
	if cfg.ContextWindowTokens <= 0 || cfg.ContextCompactRatio <= 0 || cfg.ContextCompactRatio >= 1 || cfg.ContextSummaryTokens <= 0 || cfg.AiMaxTokens+cfg.ContextSummaryTokens >= int(float64(cfg.ContextWindowTokens)*cfg.ContextCompactRatio) {
		return fmt.Errorf("context budget must leave room for input, summary and output; compact ratio must be in (0,1)")
	}
	if cfg.ReactMaxSteps <= 0 || cfg.ReactToolTimeoutMs <= 0 || cfg.ReactTotalTimeoutMs <= 0 {
		return fmt.Errorf("react runtime limits must be > 0")
	}
	if cfg.WebSearchMaxResults <= 0 || cfg.WebToolTimeoutMs <= 0 || cfg.WebFetchMaxBytes <= 0 || cfg.WebFetchMaxChars <= 0 {
		return fmt.Errorf("web tool limits must be > 0")
	}
	if cfg.VisionImageDetail != "auto" && cfg.VisionImageDetail != "low" && cfg.VisionImageDetail != "high" {
		return fmt.Errorf("vision image detail must be auto, low or high")
	}
	if _, _, err := ActiveAIProfile(AIProfileSet{Active: cfg.AiProfile, Profiles: map[string]AIProfile{
		cfg.AiProfile: {
			AIBaseURL: cfg.AiBaseUrl, AIModel: cfg.AiModel, AIKey: cfg.AiKEY,
			AITemperature: cfg.AiTemperature, AIMaxTokens: cfg.AiMaxTokens,
			AITimeout: cfg.AiTimeout, AIRetryCount: cfg.AiRetryCount,
			AIRateLimit: cfg.AiRateLimit, AIMaxConcurrency: cfg.AiMaxConcurrency, AITopP: cfg.AiTopP,
		},
	}}); err != nil {
		return err
	}
	return ValidateAIProfile(AIProfile{
		AIModelAdapters: cfg.AiModelAdapters,
		AIBaseURL:       cfg.AiBaseUrl, AIModel: cfg.AiModel, AIKey: cfg.AiKEY,
		AITemperature: cfg.AiTemperature, AIMaxTokens: cfg.AiMaxTokens,
		AITimeout: cfg.AiTimeout, AIRetryCount: cfg.AiRetryCount,
		AIRateLimit: cfg.AiRateLimit, AIMaxConcurrency: cfg.AiMaxConcurrency, AITopP: cfg.AiTopP,
	})
}

func changedScopes(before, after *Config) []ConfigScope {
	if before == nil || after == nil {
		return []ConfigScope{ScopeBot, ScopeModel, ScopeSkill, ScopeLogging, ScopeRuntime, ScopeStorage}
	}
	result := make([]ConfigScope, 0, 6)
	groupChanged := !reflect.DeepEqual(before.GroupChat, after.GroupChat) || before.GroupDecisionTimeoutMs != after.GroupDecisionTimeoutMs || before.GroupReplyConcurrency != after.GroupReplyConcurrency || before.GroupReplyMergeWindowMs != after.GroupReplyMergeWindowMs
	contextChanged := !reflect.DeepEqual([]any{before.ContextWindowTokens, before.ContextCompactRatio, before.ContextSummaryTokens, before.EnableLongTermMemory, before.EnableStyleLearning}, []any{after.ContextWindowTokens, after.ContextCompactRatio, after.ContextSummaryTokens, after.EnableLongTermMemory, after.EnableStyleLearning})
	contextChanged = contextChanged || !reflect.DeepEqual([]any{before.EnableStyleObservation, before.StyleMinObservations, before.StyleAnalysisTimeoutSeconds}, []any{after.EnableStyleObservation, after.StyleMinObservations, after.StyleAnalysisTimeoutSeconds})
	if before.OneBotWSURL != after.OneBotWSURL || !reflect.DeepEqual([]any{before.Hostadd, before.WsPort, before.HttpPort, before.TargetId, before.Token, before.AdminListenHost, before.AdminAPIKey, before.AdminCookieSecure, before.AdminCORSOrigins, before.OneBotDialTimeoutMs, before.OneBotOfflineNotifyUserID, before.OneBotForwardIDField, before.OneBotForwardMaxDepth, before.OneBotForwardMaxNodes, before.OneBotForwardMaxTextChars, before.OneBotForwardConcurrency, before.OneBotForwardTimeoutMs, before.OneBotReconnectInitialMs, before.OneBotReconnectMaxMs, before.OneBotHeartbeatIntervalMs, before.OneBotReadTimeoutMs, before.ShutdownTimeoutMs}, []any{after.Hostadd, after.WsPort, after.HttpPort, after.TargetId, after.Token, after.AdminListenHost, after.AdminAPIKey, after.AdminCookieSecure, after.AdminCORSOrigins, after.OneBotDialTimeoutMs, after.OneBotOfflineNotifyUserID, after.OneBotForwardIDField, after.OneBotForwardMaxDepth, after.OneBotForwardMaxNodes, after.OneBotForwardMaxTextChars, after.OneBotForwardConcurrency, after.OneBotForwardTimeoutMs, after.OneBotReconnectInitialMs, after.OneBotReconnectMaxMs, after.OneBotHeartbeatIntervalMs, after.OneBotReadTimeoutMs, after.ShutdownTimeoutMs}) {
		result = append(result, ScopeBot)
	}
	if !reflect.DeepEqual([]any{before.AiKEY, before.AiBaseUrl, before.AiModel, before.AiReplyModel, before.AiMemoryModel, before.AiPlannerModel, before.AiProfile, before.AiConfigFile, before.AiTemperature, before.AiMaxTokens, before.AiTimeout, before.AiRetryCount, before.AiRateLimit, before.AiMaxConcurrency, before.AiBackgroundMaxConcurrency, before.AiTopP, before.EnableWebTools, before.WebSearchProvider, before.WebSearchEndpoint, before.WebSearchAPIKey}, []any{after.AiKEY, after.AiBaseUrl, after.AiModel, after.AiReplyModel, after.AiMemoryModel, after.AiPlannerModel, after.AiProfile, after.AiConfigFile, after.AiTemperature, after.AiMaxTokens, after.AiTimeout, after.AiRetryCount, after.AiRateLimit, after.AiMaxConcurrency, after.AiBackgroundMaxConcurrency, after.AiTopP, after.EnableWebTools, after.WebSearchProvider, after.WebSearchEndpoint, after.WebSearchAPIKey}) {
		result = append(result, ScopeModel)
	}
	if !reflect.DeepEqual(before.AiModelAdapters, after.AiModelAdapters) && !containsScope(result, ScopeModel) {
		result = append(result, ScopeModel)
	}
	if !reflect.DeepEqual([]any{before.EnableSkills, before.SkillDirs, before.SkillAutoHintLimit, before.SkillCandidateMinScore, before.SkillAutoLoadMinScore, before.SkillAutoLoadMinConfidence, before.SkillMaxAutoLoaded, before.SkillForceReadOnCandidate, before.SkillResourceMaxBytes, before.SkillAllowScripts, before.SkillLoadSystem}, []any{after.EnableSkills, after.SkillDirs, after.SkillAutoHintLimit, after.SkillCandidateMinScore, after.SkillAutoLoadMinScore, after.SkillAutoLoadMinConfidence, after.SkillMaxAutoLoaded, after.SkillForceReadOnCandidate, after.SkillResourceMaxBytes, after.SkillAllowScripts, after.SkillLoadSystem}) {
		result = append(result, ScopeSkill)
	}
	if !reflect.DeepEqual([]any{before.LogLevel, before.LogToFile, before.LogFormat, before.LogEnableColor, before.EnableAIRawLog, before.LogDir}, []any{after.LogLevel, after.LogToFile, after.LogFormat, after.LogEnableColor, after.EnableAIRawLog, after.LogDir}) {
		result = append(result, ScopeLogging)
	}
	if !reflect.DeepEqual([]any{before.DataDir, before.PersistenceBackend, before.SQLitePath, before.SQLiteBusyTimeoutMs, before.SQLiteBackupDir}, []any{after.DataDir, after.PersistenceBackend, after.SQLitePath, after.SQLiteBusyTimeoutMs, after.SQLiteBackupDir}) {
		result = append(result, ScopeStorage)
	}
	if groupChanged || contextChanged || !reflect.DeepEqual([]any{before.EnableNaturalScheduler, before.EnableEmotionalMemory, before.ActiveHours, before.SleepHours, before.BaseInterval, before.RandomFactor, before.ProactiveClaimLeaseMs, before.ProactiveSkipOnPendingUser, before.ProactiveUserMessageGraceMs, before.RequestIDHeader, before.EnableHealthEndpoint, before.EnableMetrics, before.MetricsPath, before.MessageAggregateIdleWindowMs, before.MessageAggregateMaxWindowMs, before.MessageAggregateMaxMessages, before.EnableTimeContext, before.TimeContextTimezone, before.TimeContextFormat, before.EnableVisionInput, before.VisionImageDetail, before.EnableImageOCRFallback, before.EnableImageAssetReply, before.ImageAssetDir, before.ImageAssetIndexFile, before.EnableSpaceSegmentDelimiter, before.ContextRecentTurns, before.ContextSummaryMaxTurns, before.ContextOpenLoopLimit, before.EnableReactAgent, before.ReactMaxSteps, before.ReactToolTimeoutMs, before.ReactAllowWriteTools, before.ReactTraceMode, before.ReactTotalTimeoutMs, before.WebSearchMaxResults, before.WebToolTimeoutMs, before.WebFetchMaxBytes, before.WebFetchMaxChars, before.WebFetchUserAgent, before.TavilySearchDepth, before.TavilyTopic, before.TavilyIncludeAnswer, before.TavilyIncludeRawContent, before.TavilySafeSearch, before.Character, before.AllowCharacterIdentityExplanation, before.AiPrompt, before.BasePrompt, before.UserPrompt, before.CharacterPrompt}, []any{after.EnableNaturalScheduler, after.EnableEmotionalMemory, after.ActiveHours, after.SleepHours, after.BaseInterval, after.RandomFactor, after.ProactiveClaimLeaseMs, after.ProactiveSkipOnPendingUser, after.ProactiveUserMessageGraceMs, after.RequestIDHeader, after.EnableHealthEndpoint, after.EnableMetrics, after.MetricsPath, after.MessageAggregateIdleWindowMs, after.MessageAggregateMaxWindowMs, after.MessageAggregateMaxMessages, after.EnableTimeContext, after.TimeContextTimezone, after.TimeContextFormat, after.EnableVisionInput, after.VisionImageDetail, after.EnableImageOCRFallback, after.EnableImageAssetReply, after.ImageAssetDir, after.ImageAssetIndexFile, after.EnableSpaceSegmentDelimiter, after.ContextRecentTurns, after.ContextSummaryMaxTurns, after.ContextOpenLoopLimit, after.EnableReactAgent, after.ReactMaxSteps, after.ReactToolTimeoutMs, after.ReactAllowWriteTools, after.ReactTraceMode, after.ReactTotalTimeoutMs, after.WebSearchMaxResults, after.WebToolTimeoutMs, after.WebFetchMaxBytes, after.WebFetchMaxChars, after.WebFetchUserAgent, after.TavilySearchDepth, after.TavilyTopic, after.TavilyIncludeAnswer, after.TavilyIncludeRawContent, after.TavilySafeSearch, after.Character, after.AllowCharacterIdentityExplanation, after.AiPrompt, after.BasePrompt, after.UserPrompt, after.CharacterPrompt}) {
		result = append(result, ScopeRuntime)
	}
	if !containsScope(result, ScopeRuntime) && (before.OneBotImageBaseURL != after.OneBotImageBaseURL || before.OneBotImageAttemptTimeoutMs != after.OneBotImageAttemptTimeoutMs || before.OneBotImageTotalTimeoutMs != after.OneBotImageTotalTimeoutMs || before.OneBotImageFailureCooldownMs != after.OneBotImageFailureCooldownMs) {
		result = append(result, ScopeRuntime)
	}
	sort.Slice(result, func(i, j int) bool { return strings.Compare(string(result[i]), string(result[j])) < 0 })
	return result
}
