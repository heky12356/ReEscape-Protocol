package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"project-yume/internal/app"
	"project-yume/internal/config"
	"project-yume/internal/utils"
)

func main() {
	if err := run(); err != nil {
		utils.Error("应用退出失败: %v", err)
		os.Exit(1)
	}
}

func run() (returnErr error) {
	cfg := config.GetConfig()

	if err := utils.ConfigureDefaultLogger(
		utils.ParseLogLevel(cfg.LogLevel),
		false,
		cfg.LogEnableColor,
		cfg.LogDir,
		cfg.LogFormat,
	); err != nil {
		fmt.Fprintf(os.Stderr, "configure logger failed: %v\n", err)
	}
	if err := utils.ConfigureAIRawLogger(false, cfg.LogDir); err != nil {
		fmt.Fprintf(os.Stderr, "configure ai raw logger failed: %v\n", err)
	}

	utils.Info("启动 ReEscape Protocol 聊天机器人...")
	utils.Info("配置加载完成 - 目标用户: %d", cfg.TargetId)

	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupt)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	components, err := app.Bootstrap(ctx)
	if err != nil {
		return fmt.Errorf("应用启动失败: %w", err)
	}
	defer func() {
		returnErr = errors.Join(returnErr, components.Stop())
	}()

	components.StartConnectionSupervisor()

	utils.Info("所有服务已启动，机器人开始工作...")

	select {
	case <-ctx.Done():
		utils.Info("程序正常退出")
	case <-interrupt:
		utils.Info("接收到中断信号，正在关闭...")
		cancel()
	}
	return nil
}
