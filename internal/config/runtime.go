package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"project-yume/internal/character"
	"project-yume/internal/skill"
	"project-yume/internal/utils"
)

func GetEnvFilePath() string {
	envFile := os.Getenv("ENV_FILE")
	if envFile == "" {
		return ".env"
	}
	return envFile
}

func ReloadRuntimeConfig() (err error) {
	configMu.Lock()
	lockHeld := true
	previousConfig := config
	config = cloneConfig(previousConfig)
	previousCharacterManager := cm
	previousSystemBasePrompt := systemBasePrompt
	previousSkills := skill.GetManager().List()
	previousVersion := previousConfig.Version
	rollback := func() {
		config = previousConfig
		cm = previousCharacterManager
		systemBasePrompt = previousSystemBasePrompt
		skill.GetManager().ReplacePackages(previousSkills)
	}
	defer func() {
		if err != nil {
			if !lockHeld {
				configMu.Lock()
				lockHeld = true
			}
			rollback()
		}
		if lockHeld {
			configMu.Unlock()
		}
	}()

	// Active stores and flush workers are installed at Bootstrap. Reject changes
	// before loading profiles or committing callbacks rather than reporting a
	// storage configuration that the running process cannot apply.
	config.DataDir = getStringEnv("DATA_DIR", config.DataDir)
	config.PersistenceBackend = getStringEnv("PERSISTENCE_BACKEND", config.PersistenceBackend)
	if err := loadGroupChatConfig(config); err != nil {
		return err
	}
	config.SQLitePath = getStringEnv("SQLITE_PATH", config.SQLitePath)
	config.SQLiteBusyTimeoutMs = getIntEnv("SQLITE_BUSY_TIMEOUT_MS", config.SQLiteBusyTimeoutMs)
	config.SQLiteBackupDir = getStringEnv("SQLITE_BACKUP_DIR", config.SQLiteBackupDir)
	if containsScope(changedScopes(previousConfig, config), ScopeStorage) {
		return fmt.Errorf("storage settings require a process restart; runtime configuration was not changed")
	}
	config.EnvFile = GetEnvFilePath()
	config.Hostadd = getStringEnv("HOSTADD", config.Hostadd)
	config.WsPort = getStringEnv("WsPort", config.WsPort)
	if value, exists := os.LookupEnv("ONEBOT_WS_URL"); exists {
		config.OneBotWSURL = strings.TrimSpace(value)
	}
	config.HttpPort = getStringEnv("HttpPort", "8088")
	if value, exists := os.LookupEnv("ONEBOT_IMAGE_BASE_URL"); exists {
		config.OneBotImageBaseURL = strings.TrimSpace(value)
	}
	config.OneBotImageAttemptTimeoutMs = getIntEnv("ONEBOT_IMAGE_ATTEMPT_TIMEOUT_MS", config.OneBotImageAttemptTimeoutMs)
	config.OneBotImageTotalTimeoutMs = getIntEnv("ONEBOT_IMAGE_TOTAL_TIMEOUT_MS", config.OneBotImageTotalTimeoutMs)
	config.OneBotImageFailureCooldownMs = getIntEnv("ONEBOT_IMAGE_FAILURE_COOLDOWN_MS", config.OneBotImageFailureCooldownMs)
	if value, exists := os.LookupEnv("ONEBOT_OFFLINE_NOTIFY_USER_ID"); exists {
		value = strings.TrimSpace(value)
		if value == "" {
			config.OneBotOfflineNotifyUserID = 0
		} else {
			parsed, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return fmt.Errorf("ONEBOT_OFFLINE_NOTIFY_USER_ID must be a non-negative integer")
			}
			config.OneBotOfflineNotifyUserID = parsed
		}
	}
	config.OneBotForwardIDField = normalizeOneBotForwardIDField(getStringEnv("ONEBOT_FORWARD_ID_FIELD", config.OneBotForwardIDField))
	config.OneBotForwardMaxDepth = getIntEnv("ONEBOT_FORWARD_MAX_DEPTH", config.OneBotForwardMaxDepth)
	config.OneBotForwardMaxNodes = getIntEnv("ONEBOT_FORWARD_MAX_NODES", config.OneBotForwardMaxNodes)
	config.OneBotForwardMaxTextChars = getIntEnv("ONEBOT_FORWARD_MAX_TEXT_CHARS", config.OneBotForwardMaxTextChars)
	config.OneBotForwardConcurrency = getIntEnv("ONEBOT_FORWARD_CONCURRENCY", config.OneBotForwardConcurrency)
	config.OneBotForwardTimeoutMs = getIntEnv("ONEBOT_FORWARD_TIMEOUT_MS", config.OneBotForwardTimeoutMs)
	config.AiProfile = getStringEnv("AI_PROFILE", config.AiProfile)
	config.AiConfigFile = GetAIConfigFilePath()
	config.AiBackgroundMaxConcurrency = getIntEnv("AI_BACKGROUND_MAX_CONCURRENCY", 1)

	if v := os.Getenv("TARGETID"); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			config.TargetId = parsed
		}
	}

	if err := loadActiveAIProfileIntoConfig(); err != nil {
		return fmt.Errorf("load ai profile config failed: %w", err)
	}
	applyTaskModelsFromEnv()

	config.EnableNaturalScheduler = getBoolEnv("ENABLE_NATURAL_SCHEDULER", config.EnableNaturalScheduler)
	config.EnableEmotionalMemory = getBoolEnv("ENABLE_EMOTIONAL_MEMORY", config.EnableEmotionalMemory)
	config.ActiveHours = getIntArrayEnv("ACTIVE_HOURS", config.ActiveHours)
	config.SleepHours = getIntArrayEnv("SLEEP_HOURS", config.SleepHours)
	config.BaseInterval = getIntEnv("BASE_INTERVAL", config.BaseInterval)
	config.RandomFactor = getFloatEnv("RANDOM_FACTOR", config.RandomFactor)
	config.ProactiveClaimLeaseMs = getIntEnv("PROACTIVE_CLAIM_LEASE_MS", config.ProactiveClaimLeaseMs)
	config.ProactiveSkipOnPendingUser = getBoolEnv("PROACTIVE_SKIP_ON_PENDING_USER", config.ProactiveSkipOnPendingUser)
	config.ProactiveUserMessageGraceMs = getIntEnv("PROACTIVE_USER_MESSAGE_GRACE_MS", config.ProactiveUserMessageGraceMs)
	config.LogLevel = getStringEnv("LOG_LEVEL", config.LogLevel)
	config.LogToFile = getBoolEnv("LOG_TO_FILE", config.LogToFile)
	config.LogFormat = getStringEnv("LOG_FORMAT", config.LogFormat)
	config.LogEnableColor = getBoolEnv("LOG_ENABLE_COLOR", config.LogEnableColor)
	config.EnableAIRawLog = getBoolEnv("ENABLE_AI_RAW_LOG", config.EnableAIRawLog)
	config.RequestIDHeader = getStringEnv("REQUEST_ID_HEADER", config.RequestIDHeader)
	config.EnableHealthEndpoint = getBoolEnv("ENABLE_HEALTH_ENDPOINT", config.EnableHealthEndpoint)
	config.EnableMetrics = getBoolEnv("ENABLE_METRICS", config.EnableMetrics)
	config.MetricsPath = getStringEnv("METRICS_PATH", config.MetricsPath)
	config.LogDir = getStringEnv("LOG_DIR", config.LogDir)
	config.MessageAggregateIdleWindowMs = getIntEnv("MESSAGE_AGGREGATE_IDLE_WINDOW_MS", config.MessageAggregateIdleWindowMs)
	config.MessageAggregateMaxWindowMs = getIntEnv("MESSAGE_AGGREGATE_MAX_WINDOW_MS", config.MessageAggregateMaxWindowMs)
	config.MessageAggregateMaxMessages = getIntEnv("MESSAGE_AGGREGATE_MAX_MESSAGES", config.MessageAggregateMaxMessages)
	config.EnableTimeContext = getBoolEnv("ENABLE_TIME_CONTEXT", config.EnableTimeContext)
	config.TimeContextTimezone = getStringEnv("TIME_CONTEXT_TIMEZONE", config.TimeContextTimezone)
	config.TimeContextFormat = getStringEnv("TIME_CONTEXT_FORMAT", config.TimeContextFormat)
	config.EnableVisionInput = getBoolEnv("ENABLE_VISION_INPUT", config.EnableVisionInput)
	config.VisionImageDetail = getStringEnv("VISION_IMAGE_DETAIL", config.VisionImageDetail)
	config.EnableImageOCRFallback = getBoolEnv("ENABLE_IMAGE_OCR_FALLBACK", config.EnableImageOCRFallback)
	config.EnableImageAssetReply = getBoolEnv("ENABLE_IMAGE_ASSET_REPLY", config.EnableImageAssetReply)
	config.ImageAssetDir = getStringEnv("IMAGE_ASSET_DIR", config.ImageAssetDir)
	config.ImageAssetIndexFile = getStringEnv("IMAGE_ASSET_INDEX_FILE", config.ImageAssetIndexFile)
	config.EnableSpaceSegmentDelimiter = getBoolEnv("ENABLE_SPACE_SEGMENT_DELIMITER", config.EnableSpaceSegmentDelimiter)
	config.ContextRecentTurns = getIntEnv("CONTEXT_RECENT_TURNS", config.ContextRecentTurns)
	config.ContextWindowTokens = getIntEnv("CONTEXT_WINDOW_TOKENS", config.ContextWindowTokens)
	config.ContextCompactRatio = getFloatEnv("CONTEXT_COMPACT_RATIO", config.ContextCompactRatio)
	config.ContextSummaryTokens = getIntEnv("CONTEXT_SUMMARY_TOKENS", config.ContextSummaryTokens)
	config.EnableLongTermMemory = getBoolEnv("ENABLE_LONG_TERM_MEMORY", config.EnableLongTermMemory)
	config.EnableStyleLearning = getBoolEnv("ENABLE_STYLE_LEARNING", config.EnableStyleLearning)
	config.EnableStyleObservation = getBoolEnv("ENABLE_STYLE_OBSERVATION", config.EnableStyleObservation)
	config.StyleMinObservations = getIntEnv("STYLE_MIN_OBSERVATIONS", config.StyleMinObservations)
	config.StyleAnalysisTimeoutSeconds = getIntEnv("STYLE_ANALYSIS_TIMEOUT_SECONDS", config.StyleAnalysisTimeoutSeconds)
	config.ContextSummaryMaxTurns = getIntEnv("CONTEXT_SUMMARY_MAX_TURNS", config.ContextSummaryMaxTurns)
	config.ContextOpenLoopLimit = getIntEnv("CONTEXT_OPEN_LOOP_LIMIT", config.ContextOpenLoopLimit)
	config.EnableSkills = getBoolEnv("ENABLE_SKILLS", config.EnableSkills)
	config.SkillDirs = getStringArrayEnv("SKILL_DIRS", config.SkillDirs)
	config.SkillAutoHintLimit = getIntEnv("SKILL_AUTO_HINT_LIMIT", config.SkillAutoHintLimit)
	config.SkillCandidateMinScore = getIntEnv("SKILL_CANDIDATE_MIN_SCORE", config.SkillCandidateMinScore)
	config.SkillAutoLoadMinScore = getIntEnv("SKILL_AUTO_LOAD_MIN_SCORE", config.SkillAutoLoadMinScore)
	config.SkillAutoLoadMinConfidence = getFloatEnv("SKILL_AUTO_LOAD_MIN_CONFIDENCE", config.SkillAutoLoadMinConfidence)
	config.SkillMaxAutoLoaded = getIntEnv("SKILL_MAX_AUTO_LOADED", config.SkillMaxAutoLoaded)
	config.SkillForceReadOnCandidate = getBoolEnv("SKILL_FORCE_READ_ON_CANDIDATE", config.SkillForceReadOnCandidate)
	config.SkillResourceMaxBytes = getIntEnv("SKILL_RESOURCE_MAX_BYTES", config.SkillResourceMaxBytes)
	config.SkillAllowScripts = getBoolEnv("SKILL_ALLOW_SCRIPTS", config.SkillAllowScripts)
	config.SkillLoadSystem = getBoolEnv("SKILL_LOAD_SYSTEM", config.SkillLoadSystem)
	config.EnableReactAgent = getBoolEnv("ENABLE_REACT_AGENT", config.EnableReactAgent)
	config.ReactMaxSteps = getIntEnv("REACT_MAX_STEPS", config.ReactMaxSteps)
	config.ReactToolTimeoutMs = getIntEnv("REACT_TOOL_TIMEOUT_MS", config.ReactToolTimeoutMs)
	config.ReactAllowWriteTools = getBoolEnv("REACT_ALLOW_WRITE_TOOLS", config.ReactAllowWriteTools)
	config.ReactTraceMode = normalizeReactTraceMode(getStringEnv("REACT_TRACE_MODE", config.ReactTraceMode))
	config.ReactTotalTimeoutMs = getIntEnv("REACT_TOTAL_TIMEOUT_MS", config.ReactTotalTimeoutMs)
	config.EnableWebTools = getBoolEnv("ENABLE_WEB_TOOLS", config.EnableWebTools)
	config.WebSearchProvider = getStringEnv("WEB_SEARCH_PROVIDER", config.WebSearchProvider)
	if value, ok := os.LookupEnv("WEB_SEARCH_ENDPOINT"); ok {
		config.WebSearchEndpoint = value
	}
	config.WebSearchAPIKey = os.Getenv("WEB_SEARCH_API_KEY")
	config.WebSearchMaxResults = getIntEnv("WEB_SEARCH_MAX_RESULTS", config.WebSearchMaxResults)
	config.WebToolTimeoutMs = getIntEnv("WEB_TOOL_TIMEOUT_MS", config.WebToolTimeoutMs)
	config.WebFetchMaxBytes = getIntEnv("WEB_FETCH_MAX_BYTES", config.WebFetchMaxBytes)
	config.WebFetchMaxChars = getIntEnv("WEB_FETCH_MAX_CHARS", config.WebFetchMaxChars)
	config.WebFetchUserAgent = getStringEnv("WEB_FETCH_USER_AGENT", config.WebFetchUserAgent)
	config.TavilySearchDepth = normalizeTavilySearchDepth(getStringEnv("TAVILY_SEARCH_DEPTH", config.TavilySearchDepth))
	config.TavilyTopic = normalizeTavilyTopic(getStringEnv("TAVILY_TOPIC", config.TavilyTopic))
	config.TavilyIncludeAnswer = getBoolEnv("TAVILY_INCLUDE_ANSWER", config.TavilyIncludeAnswer)
	config.TavilyIncludeRawContent = getBoolEnv("TAVILY_INCLUDE_RAW_CONTENT", config.TavilyIncludeRawContent)
	config.TavilySafeSearch = getBoolEnv("TAVILY_SAFE_SEARCH", config.TavilySafeSearch)
	config.AllowCharacterIdentityExplanation = getBoolEnv("ALLOW_CHARACTER_IDENTITY_EXPLANATION", config.AllowCharacterIdentityExplanation)
	config.Character = getStringEnv("CHARACTER", config.Character)
	config.Token = os.Getenv("Token")
	config.AdminListenHost = getStringEnv("ADMIN_LISTEN_HOST", config.AdminListenHost)
	config.AdminAPIKey = os.Getenv("ADMIN_API_KEY")
	config.AdminCookieSecure = getBoolEnv("ADMIN_COOKIE_SECURE", config.AdminCookieSecure)
	config.AdminCORSOrigins = getStringArrayEnv("ADMIN_CORS_ORIGINS", config.AdminCORSOrigins)
	config.OneBotDialTimeoutMs = getIntEnv("ONEBOT_DIAL_TIMEOUT_MS", config.OneBotDialTimeoutMs)
	config.OneBotReconnectInitialMs = getIntEnv("ONEBOT_RECONNECT_INITIAL_MS", config.OneBotReconnectInitialMs)
	config.OneBotReconnectMaxMs = getIntEnv("ONEBOT_RECONNECT_MAX_MS", config.OneBotReconnectMaxMs)
	config.OneBotHeartbeatIntervalMs = getIntEnv("ONEBOT_HEARTBEAT_INTERVAL_MS", config.OneBotHeartbeatIntervalMs)
	config.OneBotReadTimeoutMs = getIntEnv("ONEBOT_READ_TIMEOUT_MS", config.OneBotReadTimeoutMs)
	config.ShutdownTimeoutMs = getIntEnv("SHUTDOWN_TIMEOUT_MS", config.ShutdownTimeoutMs)
	if err := validateConfig(config); err != nil {
		return fmt.Errorf("validate runtime config failed: %w", err)
	}

	changed := changedScopes(previousConfig, config)
	if containsScope(changed, ScopeSkill) {
		if !config.EnableSkills {
			skill.GetManager().ReplacePackages(nil)
		} else {
			packages, loadErrs := skill.LoadDirs(config.SkillDirs, skill.LoadOptions{
				Scope:         skill.ScopeProject,
				IncludeHidden: config.SkillLoadSystem,
			})
			if len(loadErrs) > 0 {
				return fmt.Errorf("load configured skills failed: %v", loadErrs[0])
			}
			skill.GetManager().ReplacePackages(packages)
		}
	}

	characterManager, err := character.NewCharacterManager(getCharacterConfigDir(), config.Character)
	if err != nil {
		return fmt.Errorf("reload character config failed: %w", err)
	}
	cm = characterManager
	systemBasePrompt = buildBasePrompt(config.EnableSpaceSegmentDelimiter)
	applyPromptSections(systemBasePrompt, os.Getenv("AI_PROMPT"))

	config.Version = previousVersion + 1
	config.UpdatedAt = time.Now()
	config.LastReloadScopes = append([]ConfigScope(nil), changed...)
	change := ReloadChange{
		PreviousVersion: previousVersion,
		Version:         config.Version,
		Scopes:          append([]ConfigScope(nil), changed...),
		AppliedAt:       config.UpdatedAt,
	}
	for _, callback := range reloadCallbacksFor(changed) {
		if lockHeld {
			configMu.Unlock()
			lockHeld = false
		}
		if err := callback(change); err != nil {
			return fmt.Errorf("apply configuration reload callback failed: %w", err)
		}
	}
	if err := utils.ConfigureDefaultLogger(
		utils.ParseLogLevel(config.LogLevel),
		config.LogToFile,
		config.LogEnableColor,
		config.LogDir,
		config.LogFormat,
	); err != nil {
		return fmt.Errorf("configure logger failed: %w", err)
	}
	if err := utils.ConfigureAIRawLogger(config.EnableAIRawLog, config.LogDir); err != nil {
		return fmt.Errorf("configure ai raw logger failed: %w", err)
	}

	return nil
}

func containsScope(scopes []ConfigScope, target ConfigScope) bool {
	for _, scope := range scopes {
		if scope == target {
			return true
		}
	}
	return false
}

func reloadSkillsFromConfig() {
	if config.EnableSkills {
		for _, err := range skill.GetManager().LoadDirsWithOptions(config.SkillDirs, skill.LoadOptions{
			Scope:         skill.ScopeProject,
			IncludeHidden: config.SkillLoadSystem,
		}) {
			utils.Warn("reload skill failed: %v", err)
		}
		return
	}
	skill.GetManager().LoadDirs(nil)
}
