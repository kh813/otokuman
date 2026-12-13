package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kardianos/service"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/logging"
	"otokuman/internal/paths"
	"otokuman/internal/updater"
	"otokuman/internal/version"
)

const (
	updaterServiceName = "otokuman-updater"
	webappServiceName  = "otokuman"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	cmd := "serve"
	var subArgs []string
	if len(args) > 0 {
		cmd = args[0]
		subArgs = args[1:]
	}
	if len(subArgs) > 0 {
		fmt.Fprintf(os.Stderr, "【エラー】updater のサブコマンド %q に不明なオプション/引数が指定されました: %v\n", cmd, subArgs)
		return 2
	}
	switch cmd {
	case "version", "-v", "--version":
		fmt.Printf("otokuman-updater %s (commit: %s)\n", version.Version, version.Commit)
		return 0
	case "serve":
		prg := &updaterProgram{}
		svc, err := service.New(prg, newUpdaterServiceConfig())
		if err != nil {
			fmt.Fprintf(os.Stderr, "updater サービス初期化エラー: %v\n", err)
			return 1
		}
		if !service.Interactive() {
			if err := svc.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "updater サービス実行エラー: %v\n", err)
				return 1
			}
			return 0
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if err := prg.runDaemon(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "updater 起動エラー: %v\n", err)
			return 1
		}
		return 0
	case "install", "uninstall":
		prg := &updaterProgram{}
		svc, err := service.New(prg, newUpdaterServiceConfig())
		if err != nil {
			fmt.Fprintf(os.Stderr, "updater サービス設定エラー: %v\n", err)
			return 1
		}
		if err := service.Control(svc, cmd); err != nil {
			fmt.Fprintf(os.Stderr, "updater サービス操作 (%s) 失敗: %v\n", cmd, err)
			return 1
		}
		fmt.Printf("サービス (%s) の %s が完了しました。\n", updaterServiceName, cmd)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "不明なサブコマンドです: %s\n", cmd)
		return 2
	}
}

func newUpdaterServiceConfig() *service.Config {
	return &service.Config{
		Name:        updaterServiceName,
		DisplayName: "otokuman アップデートサービス",
		Description: "otokuman 本体の署名検証・安全な置換・ロールバック・夜間自動更新を担当する独立サービス",
		Arguments:   []string{"serve"},
	}
}

type kardianosController struct {
	svc service.Service
}

func (c *kardianosController) Stop(ctx context.Context) error {
	return c.svc.Stop()
}

func (c *kardianosController) Start(ctx context.Context) error {
	return c.svc.Start()
}

type noopProgram struct{}

func (noopProgram) Start(service.Service) error { return nil }
func (noopProgram) Stop(service.Service) error  { return nil }

type updaterProgram struct {
	cancel context.CancelFunc
	done   chan error
}

func (p *updaterProgram) Start(s service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan error, 1)
	go func() {
		p.done <- p.runDaemon(ctx)
	}()
	return nil
}

func (p *updaterProgram) Stop(s service.Service) error {
	if p.cancel != nil {
		p.cancel()
	}
	if p.done != nil {
		select {
		case <-p.done:
		case <-time.After(15 * time.Second):
		}
	}
	return nil
}

func (p *updaterProgram) runDaemon(ctx context.Context) error {
	clk := clock.NewReal()
	layout, err := paths.Resolve()
	if err != nil {
		return err
	}
	if err := layout.EnsureDataDirs(); err != nil {
		return err
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		return err
	}
	logger, err := logging.New(layout.LogsDir(), clk, os.Stderr)
	if err != nil {
		return err
	}
	defer logger.Close()

	webappSvc, err := service.New(noopProgram{}, &service.Config{Name: webappServiceName})
	if err != nil {
		return err
	}
	ctrl := &kardianosController{svc: webappSvc}

	daemon := updater.NewDaemon(layout, cfg, ctrl, nil, clk, logger)
	daemon.StartAutoApplyScheduler(ctx)

	logger.Info("updater", "otokuman-updater サービスを開始しました", map[string]any{
		"version": version.Version,
		"ipc":     updater.DefaultIPCAddr(layout.DataDir),
	})
	return daemon.Serve(ctx)
}
