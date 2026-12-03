package app

import (
	"context"
	"fmt"
	"time"

	"project-yume/internal/admin"
	"project-yume/internal/agent"
	"project-yume/internal/aifunction"
	"project-yume/internal/assets"
	"project-yume/internal/config"
	"project-yume/internal/connect"
	"project-yume/internal/domain/affection"
	"project-yume/internal/eventlog"
	"project-yume/internal/inbound"
	"project-yume/internal/llm"
	"project-yume/internal/memory"
	"project-yume/internal/model"
	"project-yume/internal/scheduler"
	"project-yume/internal/skill"
	"project-yume/internal/state"
	"project-yume/internal/storage"
	"project-yume/internal/tools"
	"project-yume/internal/tools/catalog"
	"project-yume/internal/utils"
	"project-yume/internal/webaccess"

	"github.com/gorilla/websocket"
)

type Components struct {
	MessagePipeline  *inbound.Pipeline
	NaturalScheduler *scheduler.NaturalScheduler
	AgentRuntime     *agent.RuntimeHandle
	EventStore       eventlog.Store
	EventHooks       *eventlog.Dispatcher
	FlushWorker      *storage.FlushWorker
	Persistence      *storage.Persistence
	Groups           *GroupChatManager
}

func Bootstrap(ctx context.Context) (*Components, error) {
	cfg := config.GetConfig()

	runtimeHandle := agent.NewRuntimeHandle(NewAgentRuntime())
	components := &Components{
		MessagePipeline: inbound.NewPipeline(
			inbound.NewDedupeStage(5*time.Minute),
			inbound.NewFilterStage(),
			inbound.NewNormalizeStage(),
		),
		AgentRuntime: runtimeHandle,
		FlushWorker:  storage.NewFlushWorker(2 * time.Second),
	}

	if cfg.EnableNaturalScheduler {
		components.NaturalScheduler = scheduler.NewNaturalScheduler()
		utils.Info("自然定时器已启用")
	}
	if cfg.EnableEmotionalMemory {
		utils.Info("情感记忆系统已启用")
	}
	if cfg.EnableSkills {
		errs := skill.GetManager().LoadDirsWithOptions(cfg.SkillDirs, skill.LoadOptions{
			Scope:         skill.ScopeProject,
			IncludeHidden: cfg.SkillLoadSystem,
		})
		for _, err := range errs {
			utils.Warn("load skill failed: %v", err)
		}
		utils.Info("Skill 系统已启用: dirs=%v", cfg.SkillDirs)
	}
	utils.Info("消息聚合已启用: idle=%dms max_window=%dms max_messages=%d",
		cfg.MessageAggregateIdleWindowMs,
		cfg.MessageAggregateMaxWindowMs,
		cfg.MessageAggregateMaxMessages,
	)

	persistence, err := storage.OpenPersistence(storage.PersistenceOptions{
		Backend:         cfg.PersistenceBackend,
		DataDir:         cfg.DataDir,
		SQLitePath:      cfg.SQLitePath,
		SQLiteBackupDir: cfg.SQLiteBackupDir,
		BusyTimeout:     time.Duration(cfg.SQLiteBusyTimeoutMs) * time.Millisecond,
	})
	if err != nil {
		return nil, fmt.Errorf("open persistence backend: %w", err)
	}
	components.Persistence = persistence
	success := false
	defer func() {
		if !success {
			llm.SetAuditDatabase(nil)
			utils.SetRuntimeLogSink(nil)
			assets.SetDatabase(nil)
			_ = persistence.Close()
		}
	}()
	if err := persistence.ImportLegacySnapshots(ctx); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("import legacy JSON: %w", err)
	}
	if err := persistence.ImportLegacyEvents(ctx); err != nil {
		return nil, fmt.Errorf("import legacy events: %w", err)
	}
	assets.SetDatabase(persistence.Database())
	llm.SetAuditDatabase(persistence.Database())
	utils.SetRuntimeLogSink(func(kind, payload string) error {
		_, err := persistence.Database().Exec("INSERT INTO runtime_logs(created_at,kind,payload) VALUES(?,?,?)", time.Now().UTC().Format(time.RFC3339Nano), kind, payload)
		return err
	})
	_ = utils.ConfigureDefaultLogger(utils.ParseLogLevel(cfg.LogLevel), false, cfg.LogEnableColor, cfg.LogDir, cfg.LogFormat)
	_ = utils.ConfigureAIRawLogger(cfg.EnableAIRawLog, cfg.LogDir)
	snapshotStore := persistence.Snapshots
	if err := memory.GetPersonalityManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, err
	}
	if err := memory.GetManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("configure emotional memory persistence: %w", err)
	}
	if err := memory.GetProfileManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("configure user profile persistence: %w", err)
	}
	if err := memory.GetFactManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("configure fact memory persistence: %w", err)
	}
	if err := memory.GetStyleManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("configure style memory persistence: %w", err)
	}
	if err := state.GetManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("configure session persistence: %w", err)
	}
	if err := affection.GetManager().ConfigurePersistence(snapshotStore, components.FlushWorker); err != nil {
		_ = persistence.Close()
		return nil, fmt.Errorf("configure affection persistence: %w", err)
	}

	var eventStore eventlog.Store
	if persistence.Status().Backend == storage.BackendSQLite {
		eventStore = eventlog.NewSQLiteEventStore(persistence.Database())
	} else {
		fileEventStore, err := eventlog.NewFileStore(snapshotStore, components.FlushWorker)
		if err != nil {
			_ = persistence.Close()
			return nil, fmt.Errorf("configure event log persistence: %w", err)
		}
		eventStore = fileEventStore
		components.FlushWorker.Register(eventlog.FlushTaskName, fileEventStore.Flush)
	}
	components.EventHooks = eventlog.NewDispatcher(eventlog.HookOptions{})
	components.EventStore = eventlog.NewHookedStore(eventStore, components.EventHooks)
	eventlog.SetDefault(components.EventStore)

	components.Groups = NewGroupChatManager(persistence, runtimeHandle, components.EventStore)

	components.FlushWorker.Register(memory.FlushTaskName, memory.GetManager().Flush)
	components.FlushWorker.Register(memory.ProfileFlushTaskName, memory.GetProfileManager().Flush)
	components.FlushWorker.Register(memory.FactFlushTaskName, memory.GetFactManager().Flush)
	components.FlushWorker.Register(memory.StyleFlushTaskName, memory.GetStyleManager().Flush)
	components.FlushWorker.Register(memory.PersonalityFlushTaskName, memory.GetPersonalityManager().Flush)
	components.FlushWorker.Register(state.FlushTaskName, state.GetManager().Flush)
	components.FlushWorker.Register(affection.FlushTaskName, affection.GetManager().Flush)
	go components.FlushWorker.Run(ctx)

	go admin.Start(ctx, func() error {
		if err := config.ReloadRuntimeConfig(); err != nil {
			return err
		}
		aifunction.ReloadClient()
		aifunction.ResetRateLimiter()
		aifunction.ResetAIConcurrencyLimiter()
		runtimeHandle.Replace(NewAgentRuntime())
		return nil
	}, persistence)

	success = true
	return components, nil
}

func (c *Components) Stop() error {
	if c == nil {
		return nil
	}
	var stopErr error
	if c.FlushWorker != nil {
		stopErr = c.FlushWorker.Stop()
	}
	if c.Persistence != nil {
		llm.SetAuditDatabase(nil)
		assets.SetDatabase(nil)
		utils.SetRuntimeLogSink(nil)
		if err := c.Persistence.Close(); err != nil {
			if stopErr != nil {
				return fmt.Errorf("stop flush worker: %v; close persistence: %w", stopErr, err)
			}
			return err
		}
	}
	return stopErr
}

func StartWorkers(ctx context.Context, conn *websocket.Conn, components *Components) <-chan error {
	done := make(chan error, 1)
	if components == nil {
		done <- fmt.Errorf("components are nil")
		return done
	}

	rawMsgChan := make(chan model.Msg, 100)
	aggregatedMsgChan := make(chan model.Msg, 100)

	if components.Groups != nil {
		go components.Groups.Run(ctx, conn)
	}
	go func() {
		if components.Groups != nil {
			done <- startMessageReceiver(conn, rawMsgChan, ctx, components.Groups.Observe)
		} else {
			done <- startMessageReceiver(conn, rawMsgChan, ctx)
		}
	}()
	connect.StartKeepalive(ctx, conn)
	go inbound.NewMessageAggregator().Run(ctx, rawMsgChan, aggregatedMsgChan)
	go startAgentMessageProcessor(
		conn,
		aggregatedMsgChan,
		components.MessagePipeline,
		components.AgentRuntime,
		components.EventStore,
		components.NaturalScheduler,
		ctx,
	)

	cfg := config.GetConfig()
	sessionID := state.PrivateSessionID(cfg.TargetId)
	if components.NaturalScheduler != nil {
		go startScheduler(conn, components.NaturalScheduler, components.AgentRuntime, components.EventStore, ctx, sessionID, cfg.TargetId)
	}
	go StartStatusMonitor(ctx, sessionID)
	return done
}

func NewAgentRuntime() *agent.Runtime {
	cfg := config.GetConfig()
	registry := catalog.NewRegistry(catalogOptions(cfg))
	toolTimeout := time.Duration(cfg.ReactToolTimeoutMs) * time.Millisecond
	executor := tools.NewExecutor(
		registry,
		tools.Policy{AllowWriteTools: cfg.ReactAllowWriteTools},
		toolTimeout,
	)
	return agent.NewRuntimeWithOrchestrator(registry, executor, agent.BudgetFromConfig(), llm.NewDefaultOrchestrator())
}

func catalogOptions(cfg *config.Config) catalog.Options {
	opts := catalog.Options{}
	if cfg == nil {
		return opts
	}
	opts.SkillResourceMaxBytes = cfg.SkillResourceMaxBytes
	if !cfg.EnableWebTools {
		return opts
	}

	searchClient, err := webaccess.NewSearchClientFromConfig(cfg)
	if err != nil {
		utils.Warn("web search tools disabled: %v", err)
		return opts
	}

	opts.EnableWebTools = true
	opts.SearchClient = searchClient
	opts.FetchClient = webaccess.NewFetchClientFromConfig(cfg)
	opts.SearchMaxResults = cfg.WebSearchMaxResults
	opts.FetchMaxChars = cfg.WebFetchMaxChars
	return opts
}
