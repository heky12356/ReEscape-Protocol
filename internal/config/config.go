package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"project-yume/internal/character"
	"project-yume/internal/modeladapter"
	"project-yume/internal/utils"

	"github.com/joho/godotenv"
)

type Config struct {
	// Version and reload metadata are updated only after a validated runtime
	// configuration has been committed.
	Version          uint64
	UpdatedAt        time.Time
	LastReloadScopes []ConfigScope
	// 基础配置
	Hostadd                           string
	WsPort                            string
	HttpPort                          string
	TargetId                          int64
	AiKEY                             string
	AiBaseUrl                         string
	AiPrompt                          string
	BasePrompt                        string
	UserPrompt                        string
	CharacterPrompt                   string
	AiModel                           string
	AiReplyModel                      string
	AiMemoryModel                     string
	AiPlannerModel                    string
	AiProfile                         string
	AiConfigFile                      string
	AiModelAdapters                   []modeladapter.Rule
	EnvFile                           string
	Character                         string
	AllowCharacterIdentityExplanation bool
	Token                             string
	AdminListenHost                   string
	AdminAPIKey                       string
	AdminCookieSecure                 bool
	AdminCORSOrigins                  []string
	OneBotDialTimeoutMs               int
	OneBotWSURL                       string
	OneBotImageBaseURL                string
	OneBotImageAttemptTimeoutMs       int
	OneBotImageTotalTimeoutMs         int
	OneBotImageFailureCooldownMs      int
	OneBotOfflineNotifyUserID         int64
	OneBotForwardIDField              string
	OneBotForwardMaxDepth             int
	OneBotForwardMaxNodes             int
	OneBotForwardMaxTextChars         int
	OneBotForwardConcurrency          int
	OneBotForwardTimeoutMs            int
	OneBotReconnectInitialMs          int
	OneBotReconnectMaxMs              int
	OneBotHeartbeatIntervalMs         int
	OneBotReadTimeoutMs               int
	ShutdownTimeoutMs                 int

	// 调度器配置
	EnableNaturalScheduler      bool    // 启用自然定时器
	EnableEmotionalMemory       bool    // 启用情感记忆
	ActiveHours                 []int   // 活跃时间段
	SleepHours                  []int   // 休息时间段
	BaseInterval                int     // 基础发送间隔(分钟)
	RandomFactor                float64 // 随机因子
	ProactiveClaimLeaseMs       int     // 主动 turn claim 租约(毫秒)
	ProactiveSkipOnPendingUser  bool    // 用户 turn pending/running 时跳过主动触达
	ProactiveUserMessageGraceMs int     // 用户消息保护窗口(毫秒)

	// AI配置增强
	AiTemperature              float32 // AI温度参数
	AiMaxTokens                int     // 最大token数
	AiTimeout                  int     // AI请求超时(秒)
	AiRetryCount               int     // AI请求重试次数
	AiRateLimit                int     // AI请求速率限制(每分钟)
	AiBackgroundMaxConcurrency int     // 后台模型任务并发上限，0 不限制
	AiMaxConcurrency           int     // AI同时在途请求上限
	AiTopP                     float32 // AI top_p参数

	// 日志配置
	LogLevel       string // 日志级别
	LogToFile      bool   // 是否记录到文件
	LogFormat      string // 日志格式，text/json
	LogEnableColor bool   // 控制台日志颜色
	EnableAIRawLog bool   // 是否记录 AI 原始调用日志

	// 可观测性配置
	RequestIDHeader      string // 请求 ID Header
	EnableHealthEndpoint bool   // 启用健康检查接口
	EnableMetrics        bool   // 启用指标接口
	MetricsPath          string // 指标接口路径

	// 存储配置
	DataDir             string // 数据目录
	LogDir              string // 日志目录
	PersistenceBackend  string // 运行时持久化后端固定为 sqlite
	SQLitePath          string // SQLite 数据库文件路径
	SQLiteBusyTimeoutMs int    // SQLite busy_timeout（毫秒）
	SQLiteBackupDir     string // SQLite 备份目录

	// 功能开关
	MessageAggregateIdleWindowMs int  // 消息聚合空闲窗口(毫秒)
	MessageAggregateMaxWindowMs  int  // 消息聚合最大窗口(毫秒)
	MessageAggregateMaxMessages  int  // 单次消息聚合最大条数
	EnableTimeContext            bool // 启用动态时间上下文
	TimeContextTimezone          string
	TimeContextFormat            string
	EnableVisionInput            bool   // 未匹配模型的兼容视觉开关；已知型号由适配层自动判断
	VisionImageDetail            string // high/low/auto
	EnableImageOCRFallback       bool   // 文本模型场景下启用图片 OCR 补充
	EnableImageAssetReply        bool   // 启用图片素材回复
	ImageAssetDir                string // 图片素材目录
	ImageAssetIndexFile          string // 图片素材索引文件
	EnableSpaceSegmentDelimiter  bool   // 兼容旧配置；分段由 submit_chat_reply 与规则兜底决定
	ContextRecentTurns           int    // prompt 中保留的最近 turn 数
	ContextSummaryMaxTurns       int    // rolling summary 覆盖的历史 turn 上限
	ContextOpenLoopLimit         int    // prompt 中注入的 open loop 数量
	ContextWindowTokens          int    // 模型上下文窗口（含输出预留），估算 token
	ContextCompactRatio          float64
	ContextSummaryTokens         int
	EnableLongTermMemory         bool // 自动提取明确的用户事实和偏好
	EnableStyleLearning          bool // 持久表达学习与自动召回
	GroupChat                    GroupChatConfig
	GroupReplyConcurrency        int  // 每群回复并发，0 不限制
	GroupReplyMergeWindowMs      int  // 同成员补充合并窗口
	GroupDecisionTimeoutMs       int  // 群聊参与判断超时（毫秒）
	EnableStyleObservation       bool // 语义观察普通对话、教学和反馈
	StyleMinObservations         int  // 候选晋升需要的独立回合数
	StyleAnalysisTimeoutSeconds  int  // 表达观察的独立超时
	EnableSkills                 bool // 启用标准 Agent Skill 包
	SkillDirs                    []string
	SkillAutoHintLimit           int
	SkillCandidateMinScore       int
	SkillAutoLoadMinScore        int
	SkillAutoLoadMinConfidence   float64
	SkillMaxAutoLoaded           int
	SkillForceReadOnCandidate    bool
	SkillResourceMaxBytes        int
	SkillAllowScripts            bool
	SkillLoadSystem              bool

	// ReAct Agent 配置
	EnableReactAgent     bool   // 启用 ReAct Agent Runtime
	ReactMaxSteps        int    // 单轮最大 tool loop 步数
	ReactToolTimeoutMs   int    // 单个工具超时(毫秒)
	ReactAllowWriteTools bool   // 是否允许写工具产生副作用
	ReactTraceMode       string // trace 记录模式: off/basic/full
	ReactTotalTimeoutMs  int    // 单轮总超时(毫秒)

	// ReAct Web Tool 配置
	EnableWebTools          bool
	WebSearchProvider       string
	WebSearchEndpoint       string
	WebSearchAPIKey         string
	WebSearchMaxResults     int
	WebToolTimeoutMs        int
	WebFetchMaxBytes        int
	WebFetchMaxChars        int
	WebFetchUserAgent       string
	TavilySearchDepth       string
	TavilyTopic             string
	TavilyIncludeAnswer     bool
	TavilyIncludeRawContent bool
	TavilySafeSearch        bool
}

type ConfigScope string

const (
	ScopeBot     ConfigScope = "bot"
	ScopeModel   ConfigScope = "model"
	ScopeSkill   ConfigScope = "skill"
	ScopeLogging ConfigScope = "logging"
	ScopeRuntime ConfigScope = "runtime"
	ScopeStorage ConfigScope = "storage"
)

type ReloadChange struct {
	PreviousVersion uint64
	Version         uint64
	Scopes          []ConfigScope
	AppliedAt       time.Time
}

type ReloadCallback func(ReloadChange) error

var config = &Config{Version: 1, UpdatedAt: time.Now()}

var (
	cm                *character.CharacterManager
	systemBasePrompt  string
	configMu          sync.RWMutex
	reloadCallbacksMu sync.RWMutex
	reloadCallbacks   = make(map[ConfigScope][]ReloadCallback)
)

func init() {
	envFile := os.Getenv("ENV_FILE")
	if envFile == "" {
		envFile = ".env"
	}
	config.EnvFile = envFile
	if err := godotenv.Load(envFile); err != nil {
		utils.Warn("env file not loaded (%s), fallback to system env only: %v", envFile, err)
	}

	// 基础配置
	config.Hostadd = os.Getenv("HOSTADD")
	config.WsPort = os.Getenv("WsPort")
	config.HttpPort = os.Getenv("HttpPort")
	config.TargetId, _ = strconv.ParseInt(os.Getenv("TARGETID"), 10, 64)
	config.AiKEY = os.Getenv("AI_KEY")
	config.AiBaseUrl = os.Getenv("AI_BASEURL")
	config.EnableSpaceSegmentDelimiter = getBoolEnv("ENABLE_SPACE_SEGMENT_DELIMITER", false)
	basePrompt := buildBasePrompt(config.EnableSpaceSegmentDelimiter)
	systemBasePrompt = basePrompt
	config.UserPrompt = os.Getenv("AI_PROMPT")
	config.AiModel = os.Getenv("AI_MODEL")
	config.AiProfile = getStringEnv("AI_PROFILE", "default")
	config.AiConfigFile = GetAIConfigFilePath()
	config.Character = getStringEnv("CHARACTER", "default")
	config.AllowCharacterIdentityExplanation = getBoolEnv("ALLOW_CHARACTER_IDENTITY_EXPLANATION", false)
	config.Token = os.Getenv("Token")
	config.AdminListenHost = getStringEnv("ADMIN_LISTEN_HOST", "127.0.0.1")
	config.AdminAPIKey = os.Getenv("ADMIN_API_KEY")
	config.AdminCORSOrigins = getStringArrayEnv("ADMIN_CORS_ORIGINS", []string{"http://127.0.0.1:8088", "http://localhost:8088", "http://localhost:5173"})
	config.OneBotDialTimeoutMs = getIntEnv("ONEBOT_DIAL_TIMEOUT_MS", 10000)
	config.OneBotWSURL = strings.TrimSpace(os.Getenv("ONEBOT_WS_URL"))
	config.OneBotImageBaseURL = strings.TrimSpace(os.Getenv("ONEBOT_IMAGE_BASE_URL"))
	config.OneBotImageAttemptTimeoutMs = getIntEnv("ONEBOT_IMAGE_ATTEMPT_TIMEOUT_MS", 3000)
	config.OneBotImageTotalTimeoutMs = getIntEnv("ONEBOT_IMAGE_TOTAL_TIMEOUT_MS", 10000)
	config.OneBotImageFailureCooldownMs = getIntEnv("ONEBOT_IMAGE_FAILURE_COOLDOWN_MS", 300000)
	if notifyUserID, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("ONEBOT_OFFLINE_NOTIFY_USER_ID")), 10, 64); err == nil && notifyUserID >= 0 {
		config.OneBotOfflineNotifyUserID = notifyUserID
	}
	config.OneBotForwardIDField = normalizeOneBotForwardIDField(getStringEnv("ONEBOT_FORWARD_ID_FIELD", "auto"))
	config.OneBotForwardMaxDepth = getIntEnv("ONEBOT_FORWARD_MAX_DEPTH", 3)
	config.OneBotForwardMaxNodes = getIntEnv("ONEBOT_FORWARD_MAX_NODES", 100)
	config.OneBotForwardMaxTextChars = getIntEnv("ONEBOT_FORWARD_MAX_TEXT_CHARS", 8000)
	config.OneBotForwardConcurrency = getIntEnv("ONEBOT_FORWARD_CONCURRENCY", 4)
	config.OneBotForwardTimeoutMs = getIntEnv("ONEBOT_FORWARD_TIMEOUT_MS", 10000)
	config.OneBotReconnectInitialMs = getIntEnv("ONEBOT_RECONNECT_INITIAL_MS", 1000)
	config.OneBotReconnectMaxMs = getIntEnv("ONEBOT_RECONNECT_MAX_MS", 30000)
	config.OneBotHeartbeatIntervalMs = getIntEnv("ONEBOT_HEARTBEAT_INTERVAL_MS", 15000)
	config.OneBotReadTimeoutMs = getIntEnv("ONEBOT_READ_TIMEOUT_MS", 45000)
	config.ShutdownTimeoutMs = getIntEnv("SHUTDOWN_TIMEOUT_MS", 10000)

	// 调度器配置
	config.EnableNaturalScheduler = getBoolEnv("ENABLE_NATURAL_SCHEDULER", true)
	config.EnableEmotionalMemory = getBoolEnv("ENABLE_EMOTIONAL_MEMORY", true)
	config.ActiveHours = getIntArrayEnv("ACTIVE_HOURS", []int{9, 10, 11, 14, 15, 16, 19, 20, 21})
	config.SleepHours = getIntArrayEnv("SLEEP_HOURS", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 22, 23})
	config.BaseInterval = getIntEnv("BASE_INTERVAL", 45)
	config.RandomFactor = getFloatEnv("RANDOM_FACTOR", 0.5)
	config.ProactiveClaimLeaseMs = getIntEnv("PROACTIVE_CLAIM_LEASE_MS", 120000)
	config.ProactiveSkipOnPendingUser = getBoolEnv("PROACTIVE_SKIP_ON_PENDING_USER", true)
	config.ProactiveUserMessageGraceMs = getIntEnv("PROACTIVE_USER_MESSAGE_GRACE_MS", 30000)

	// AI配置增强
	config.AiTemperature = float32(getFloatEnv("AI_TEMPERATURE", 1.0))
	config.AiMaxTokens = getIntEnv("AI_MAX_TOKENS", 2000)
	config.AiTimeout = getIntEnv("AI_TIMEOUT", 30)
	config.AiRetryCount = getIntEnv("AI_RETRY_COUNT", 3)
	config.AiRateLimit = getIntEnv("AI_RATE_LIMIT", 20)
	config.AiBackgroundMaxConcurrency = getIntEnv("AI_BACKGROUND_MAX_CONCURRENCY", 1)
	config.AiMaxConcurrency = getIntEnv("AI_MAX_CONCURRENCY", 10)
	config.AiTopP = float32(getFloatEnv("AI_TOP_P", 0.9))

	if err := loadActiveAIProfileIntoConfig(); err != nil {
		utils.Warn("load ai profile config failed, fallback env values: %v", err)
	}
	applyTaskModelsFromEnv()

	// 日志配置
	config.LogLevel = getStringEnv("LOG_LEVEL", "INFO")
	config.LogToFile = getBoolEnv("LOG_TO_FILE", true)
	config.LogFormat = getStringEnv("LOG_FORMAT", "text")
	config.LogEnableColor = getBoolEnv("LOG_ENABLE_COLOR", true)
	config.EnableAIRawLog = getBoolEnv("ENABLE_AI_RAW_LOG", false)
	config.RequestIDHeader = getStringEnv("REQUEST_ID_HEADER", "X-Request-ID")
	config.EnableHealthEndpoint = getBoolEnv("ENABLE_HEALTH_ENDPOINT", true)
	config.EnableMetrics = getBoolEnv("ENABLE_METRICS", true)
	config.MetricsPath = getStringEnv("METRICS_PATH", "/metrics")

	// 存储配置
	config.DataDir = getStringEnv("DATA_DIR", "./data")
	config.LogDir = getStringEnv("LOG_DIR", "./logs")
	config.PersistenceBackend = "sqlite"
	_ = os.Setenv("PERSISTENCE_BACKEND", "sqlite")
	config.SQLitePath = getStringEnv("SQLITE_PATH", filepath.Join(config.DataDir, "runtime.sqlite"))
	config.SQLiteBusyTimeoutMs = getIntEnv("SQLITE_BUSY_TIMEOUT_MS", 5000)
	config.SQLiteBackupDir = getStringEnv("SQLITE_BACKUP_DIR", filepath.Join(config.DataDir, "backups"))

	// 功能开关
	config.MessageAggregateIdleWindowMs = getIntEnv("MESSAGE_AGGREGATE_IDLE_WINDOW_MS", 2000)
	config.MessageAggregateMaxWindowMs = getIntEnv("MESSAGE_AGGREGATE_MAX_WINDOW_MS", 10000)
	config.MessageAggregateMaxMessages = getIntEnv("MESSAGE_AGGREGATE_MAX_MESSAGES", 5)
	config.EnableTimeContext = getBoolEnv("ENABLE_TIME_CONTEXT", true)
	config.TimeContextTimezone = getStringEnv("TIME_CONTEXT_TIMEZONE", "Asia/Shanghai")
	config.TimeContextFormat = getStringEnv("TIME_CONTEXT_FORMAT", "2006-01-02 15:04:05")
	config.EnableVisionInput = getBoolEnv("ENABLE_VISION_INPUT", false)
	config.VisionImageDetail = getStringEnv("VISION_IMAGE_DETAIL", "auto")
	config.EnableImageOCRFallback = getBoolEnv("ENABLE_IMAGE_OCR_FALLBACK", false)
	config.EnableImageAssetReply = getBoolEnv("ENABLE_IMAGE_ASSET_REPLY", true)
	config.ImageAssetDir = getStringEnv("IMAGE_ASSET_DIR", "./assets/images")
	config.ImageAssetIndexFile = getStringEnv("IMAGE_ASSET_INDEX_FILE", "./assets/images/index.json")
	config.ContextRecentTurns = getIntEnv("CONTEXT_RECENT_TURNS", 8)
	config.ContextWindowTokens = getIntEnv("CONTEXT_WINDOW_TOKENS", 32768)
	config.ContextCompactRatio = getFloatEnv("CONTEXT_COMPACT_RATIO", 0.8)
	config.ContextSummaryTokens = getIntEnv("CONTEXT_SUMMARY_TOKENS", 1024)
	config.EnableLongTermMemory = getBoolEnv("ENABLE_LONG_TERM_MEMORY", true)
	config.EnableStyleLearning = getBoolEnv("ENABLE_STYLE_LEARNING", true)
	if err := loadGroupChatConfig(config); err != nil {
		panic(err)
	}
	config.EnableStyleObservation = getBoolEnv("ENABLE_STYLE_OBSERVATION", true)
	config.StyleMinObservations = getIntEnv("STYLE_MIN_OBSERVATIONS", 3)
	config.StyleAnalysisTimeoutSeconds = getIntEnv("STYLE_ANALYSIS_TIMEOUT_SECONDS", 10)
	config.ContextSummaryMaxTurns = getIntEnv("CONTEXT_SUMMARY_MAX_TURNS", 24)
	config.ContextOpenLoopLimit = getIntEnv("CONTEXT_OPEN_LOOP_LIMIT", 4)
	config.EnableSkills = getBoolEnv("ENABLE_SKILLS", true)
	config.SkillDirs = getStringArrayEnv("SKILL_DIRS", []string{"./config/skills"})
	config.SkillAutoHintLimit = getIntEnv("SKILL_AUTO_HINT_LIMIT", 3)
	config.SkillCandidateMinScore = getIntEnv("SKILL_CANDIDATE_MIN_SCORE", 8)
	config.SkillAutoLoadMinScore = getIntEnv("SKILL_AUTO_LOAD_MIN_SCORE", 16)
	config.SkillAutoLoadMinConfidence = getFloatEnv("SKILL_AUTO_LOAD_MIN_CONFIDENCE", 0.75)
	config.SkillMaxAutoLoaded = getIntEnv("SKILL_MAX_AUTO_LOADED", 1)
	config.SkillForceReadOnCandidate = getBoolEnv("SKILL_FORCE_READ_ON_CANDIDATE", false)
	config.SkillResourceMaxBytes = getIntEnv("SKILL_RESOURCE_MAX_BYTES", 65536)
	config.SkillAllowScripts = getBoolEnv("SKILL_ALLOW_SCRIPTS", false)
	config.SkillLoadSystem = getBoolEnv("SKILL_LOAD_SYSTEM", false)
	reloadSkillsFromConfig()
	config.EnableReactAgent = getBoolEnv("ENABLE_REACT_AGENT", true)
	config.ReactMaxSteps = getIntEnv("REACT_MAX_STEPS", 4)
	config.ReactToolTimeoutMs = getIntEnv("REACT_TOOL_TIMEOUT_MS", 3000)
	config.ReactAllowWriteTools = getBoolEnv("REACT_ALLOW_WRITE_TOOLS", false)
	config.ReactTraceMode = normalizeReactTraceMode(getStringEnv("REACT_TRACE_MODE", "basic"))
	config.ReactTotalTimeoutMs = getIntEnv("REACT_TOTAL_TIMEOUT_MS", 600000)
	config.EnableWebTools = getBoolEnv("ENABLE_WEB_TOOLS", false)
	config.WebSearchProvider = getStringEnv("WEB_SEARCH_PROVIDER", "searxng")
	config.WebSearchEndpoint = getStringEnv("WEB_SEARCH_ENDPOINT", "")
	config.WebSearchAPIKey = os.Getenv("WEB_SEARCH_API_KEY")
	config.WebSearchMaxResults = getIntEnv("WEB_SEARCH_MAX_RESULTS", 5)
	config.WebToolTimeoutMs = getIntEnv("WEB_TOOL_TIMEOUT_MS", 8000)
	config.WebFetchMaxBytes = getIntEnv("WEB_FETCH_MAX_BYTES", 1048576)
	config.WebFetchMaxChars = getIntEnv("WEB_FETCH_MAX_CHARS", 6000)
	config.WebFetchUserAgent = getStringEnv("WEB_FETCH_USER_AGENT", "ReEscapeProtocolBot/1.0")
	config.TavilySearchDepth = normalizeTavilySearchDepth(getStringEnv("TAVILY_SEARCH_DEPTH", "basic"))
	config.TavilyTopic = normalizeTavilyTopic(getStringEnv("TAVILY_TOPIC", "general"))
	config.TavilyIncludeAnswer = getBoolEnv("TAVILY_INCLUDE_ANSWER", false)
	config.TavilyIncludeRawContent = getBoolEnv("TAVILY_INCLUDE_RAW_CONTENT", false)
	config.TavilySafeSearch = getBoolEnv("TAVILY_SAFE_SEARCH", false)

	characterManager, err := character.NewCharacterManager(getCharacterConfigDir(), config.Character)
	if err != nil {
		utils.Error("Failed to create character manager: %v", err)
		os.Exit(1)
	}
	cm = characterManager
	applyPromptSections(systemBasePrompt, config.UserPrompt)
}

func GetConfig() *Config {
	configMu.RLock()
	defer configMu.RUnlock()
	return config
}

// RegisterReloadCallback registers a callback for a changed configuration
// scope. Callbacks run after candidate validation and before the new version is
// committed. Returning an error aborts the reload.
func RegisterReloadCallback(scope ConfigScope, callback ReloadCallback) {
	if callback == nil {
		return
	}
	reloadCallbacksMu.Lock()
	reloadCallbacks[scope] = append(reloadCallbacks[scope], callback)
	reloadCallbacksMu.Unlock()
}

func reloadCallbacksFor(scopes []ConfigScope) []ReloadCallback {
	reloadCallbacksMu.RLock()
	defer reloadCallbacksMu.RUnlock()
	callbacks := make([]ReloadCallback, 0)
	for _, scope := range scopes {
		callbacks = append(callbacks, reloadCallbacks[scope]...)
	}
	return callbacks
}

func clearReloadCallbacks() {
	reloadCallbacksMu.Lock()
	reloadCallbacks = make(map[ConfigScope][]ReloadCallback)
	reloadCallbacksMu.Unlock()
}

func getStringEnv(key string, defaultValue string) string {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	return value
}

func getBoolEnv(key string, defaultValue bool) bool {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	result, err := strconv.ParseBool(value)
	if err != nil {
		return defaultValue
	}
	return result
}

func getIntEnv(key string, defaultValue int) int {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	result, err := strconv.Atoi(value)
	if err != nil {
		return defaultValue
	}
	return result
}

func getFloatEnv(key string, defaultValue float64) float64 {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	result, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return defaultValue
	}
	return result
}

func getIntArrayEnv(key string, defaultValue []int) []int {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}

	parts := strings.Split(value, ",")
	result := make([]int, 0, len(parts))

	for _, part := range parts {
		if num, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
			result = append(result, num)
		}
	}

	if len(result) == 0 {
		return defaultValue
	}

	return result
}

func getStringArrayEnv(key string, defaultValue []string) []string {
	value := os.Getenv(key)
	if value == "" {
		return append([]string(nil), defaultValue...)
	}

	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			result = append(result, part)
		}
	}
	if len(result) == 0 {
		return append([]string(nil), defaultValue...)
	}
	return result
}

func normalizeReactTraceMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "full":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "basic"
	}
}

func normalizeTavilySearchDepth(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "advanced":
		return "advanced"
	default:
		return "basic"
	}
}

func normalizeTavilyTopic(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "news":
		return "news"
	default:
		return "general"
	}
}

func buildBasePrompt(enableSpaceSegmentDelimiter bool) string {
	_ = enableSpaceSegmentDelimiter
	segmentInstruction := `1. 所有最终回复必须调用 submit_chat_reply，并使用 segments 数组按自然聊天语义明确表示每一段。普通文本中的 "$"、单个换行和空行都属于正文，不会被自动拆段`
	replyFormatExample := `submit_chat_reply({"segments":[{"text":"第一段内容"},{"text":"第二段内容"},{"text":"第三段内容"}]})`

	return strings.TrimSpace(`
	【技术指令】
	0. 注意将无意义的乱码去掉
	` + segmentInstruction + `
	2. 普通聊天每段建议控制在50字以内；代码、命令、公式、列表和引用可以作为一个完整消息原样发送
	3. 分段应该符合语义完整性
	4. 避免在一个完整的句子中间分段，例如逗号 \,\ 处。尽量在句号之后分段 
	5. 不要使用表情

	【回复格式示例】
	` + replyFormatExample + `
	`)
}
