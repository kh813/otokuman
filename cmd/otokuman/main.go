package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kardianos/service"

	"otokuman/internal/api"
	"otokuman/internal/auth"
	"otokuman/internal/backup"
	"otokuman/internal/check"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/logging"
	"otokuman/internal/media"
	"otokuman/internal/notify"
	"otokuman/internal/ocr"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
	"otokuman/internal/security"
	"otokuman/internal/tlsutil"
	"otokuman/internal/updater"
	"otokuman/internal/version"
	"otokuman/internal/web"
)

const webappServiceName = "otokuman"

func main() {
	os.Exit(run(os.Args[1:]))
}

func parseFlagsStrict(fs *flag.FlagSet, args []string) int {
	var errBuf strings.Builder
	fs.SetOutput(&errBuf)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage()
			return 0
		}
		fmt.Fprintf(os.Stderr, "【エラー】無効なオプションが指定されました (%s): %v\n", fs.Name(), err)
		fmt.Fprintln(os.Stderr, "正しい使い方を確認してください（otokuman help）。")
		printUsage()
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "【エラー】不明な引数が指定されました (%s): %s\n", fs.Name(), strings.Join(fs.Args(), " "))
		fmt.Fprintln(os.Stderr, "正しい使い方を確認してください（otokuman help）。")
		printUsage()
		return 2
	}
	return -1 // continue execution
}

func run(args []string) int {
	cmd := "serve"
	var subArgs []string
	if len(args) > 0 {
		switch args[0] {
		case "-v", "--version", "version":
			cmd = "version"
			subArgs = args[1:]
		case "-h", "--help", "help":
			cmd = "help"
			subArgs = args[1:]
		default:
			if !strings.HasPrefix(args[0], "-") {
				cmd = args[0]
				subArgs = args[1:]
			} else {
				subArgs = args
			}
		}
	}

	switch cmd {
	case "version":
		fs := flag.NewFlagSet("version", flag.ContinueOnError)
		if code := parseFlagsStrict(fs, subArgs); code >= 0 {
			return code
		}
		fmt.Println(version.String())
		return 0
	case "help":
		fs := flag.NewFlagSet("help", flag.ContinueOnError)
		if code := parseFlagsStrict(fs, subArgs); code >= 0 {
			return code
		}
		printUsage()
		return 0
	case "serve":
		return runServe(subArgs)
	case "check":
		return runCheck(subArgs)
	case "backup":
		return runBackup(subArgs)
	case "selftest":
		return runSelfTest(subArgs)
	case "update", "upgrade":
		return runUpdate(subArgs)
	case "passwd":
		return runPasswd(subArgs)
	case "install":
		return runServiceControl("install", subArgs)
	case "uninstall":
		return runServiceControl("uninstall", subArgs)
	default:
		fmt.Fprintf(os.Stderr, "【エラー】不明なサブコマンドです: %s\n", cmd)
		printUsage()
		return 2
	}
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	devNoAuth := fs.Bool("dev-no-auth", false, "互換用オプション（既定で auth.mode=none はそのまま起動できます）")
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}
	allowNoAuth := *devNoAuth || os.Getenv("OTOKUMAN_DEV_NO_AUTH") == "1"

	prg := &webappProgram{allowNoAuth: allowNoAuth}
	svcCfg := newWebappServiceConfig("")
	svc, err := service.New(prg, svcCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "サービス初期化に失敗しました: %v\n", err)
		return 1
	}

	// If running under Windows Service / systemd / launchd (non-interactive), run via kardianos/service
	if !service.Interactive() {
		if err := svc.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "サービス実行エラー: %v\n", err)
			return 1
		}
		return 0
	}

	// Interactive CLI mode
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := prg.runServer(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "サーバ起動に失敗しました: %v\n", err)
		return 1
	}
	return 0
}

type webappProgram struct {
	allowNoAuth bool
	cancel      context.CancelFunc
	done        chan error
}

func (p *webappProgram) Start(s service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan error, 1)
	go func() {
		p.done <- p.runServer(ctx)
	}()
	return nil
}

func (p *webappProgram) Stop(s service.Service) error {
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

// runServer executes the full startup sequence defined in spec section 4.
func (p *webappProgram) runServer(ctx context.Context) error {
	clk := clock.NewReal()

	// 1. Resolve INSTALL_DIR / DATA_DIR & create missing dirs
	layout, err := paths.Resolve()
	if err != nil {
		return err
	}
	if err := layout.EnsureDataDirs(); err != nil {
		return err
	}

	// 2. Load or generate default config.yaml (never overwrites existing)
	cfg, created, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		return err
	}
	if err := cfg.Validate(config.ValidateOptions{
		AllowNoAuth:      p.allowNoAuth,
		RequireServeAuth: true,
	}); err != nil {
		return err
	}

	logger, err := logging.New(layout.LogsDir(), clk, os.Stderr)
	if err != nil {
		return err
	}
	defer logger.Close()

	if created {
		logger.Info("startup", "既定の config.yaml を生成しました", map[string]any{"path": layout.ConfigFile()})
	}

	// 3. Open DB, apply PRAGMAs, run pending migrations (with automatic pre-migration backup)
	database, err := db.Open(layout.DBFile())
	if err != nil {
		return err
	}
	defer database.Close()

	applied, preBk, err := database.Migrate(ctx, layout.BackupsDir(), clk)
	if err != nil {
		return err
	}
	if applied > 0 {
		logger.Info("db", "マイグレーションを適用しました", map[string]any{"applied": applied, "pre_backup": preBk})
	}
	repository := repo.New(database, clk)

	// 4. Initialize OCR provider & check Ollama readiness (non-fatal if offline)
	var ocrProv ocr.Provider
	if prov, err := ocr.NewProvider(cfg.OCR, nil); err == nil {
		ocrProv = prov
		ready, detail := prov.CheckReady(ctx)
		if ready {
			logger.Info("ocr", "OCR 接続確認完了", map[string]any{"detail": detail})
		} else {
			logger.Warn("ocr", "OCR は現在利用できません（手動入力は利用可能）", map[string]any{"detail": detail})
		}
	} else {
		logger.Warn("ocr", "OCR プロバイダの初期化をスキップしました", map[string]any{"error": err.Error()})
	}

	mediaSvc := media.NewService(layout, cfg, repository, ocrProv, clk, logger)
	defer mediaSvc.Close()

	// 5. Clean up expired uploads/tmp/ files on startup (and periodically every hour)
	if removed, err := mediaSvc.CleanupExpiredTmp(ctx); err == nil && removed > 0 {
		logger.Info("media", "期限切れの一時画像を削除しました", map[string]any{"count": removed})
	}
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = mediaSvc.CleanupExpiredTmp(ctx)
			}
		}
	}()

	// 6. Start notification scheduler (with startup catch-up) & daily backup scheduler
	notifySvc := notify.NewService(cfg, database, nil, clk, logger)
	notifySvc.StartScheduler(ctx)

	backupMgr := backup.NewManager(layout, cfg, database, repository, clk, logger)
	backupMgr.StartScheduler(ctx)

	// Static PWA handler (go:embed or external static_dir override)
	staticHandler, err := web.NewHandler(cfg.Server.StaticDir)
	if err != nil {
		return err
	}

	// Auth verifier, Basic password lock, Security service, & Update manager
	verifier := auth.NewVerifier(cfg.Auth, auth.WithClock(clk))
	basicLock := auth.NewBasicLockManager(cfg.Auth, database, clk)
	securitySvc := security.NewService(layout, cfg, basicLock, logger)
	var apiServer *api.Server
	updateMgr := updater.NewManager(layout, cfg, nil, backupMgr, nil, clk, logger)

	apiServer = api.NewServer(cfg, repository, verifier, logger,
		api.WithBasicLock(basicLock),
		api.WithOllamaChecker(mediaSvc),
		api.WithMediaHandler(mediaSvc),
		api.WithNotifyHandler(notifySvc),
		api.WithUpdateHandler(updateMgr),
		api.WithSecurityHandler(securitySvc),
		api.WithStaticHandler(staticHandler),
	)

	// Re-create updateMgr wired with apiServer as MaintenanceSetter
	updateMgr = updater.NewManager(layout, cfg, nil, backupMgr, apiServer, clk, logger)
	apiServer = api.NewServer(cfg, repository, verifier, logger,
		api.WithBasicLock(basicLock),
		api.WithOllamaChecker(mediaSvc),
		api.WithMediaHandler(mediaSvc),
		api.WithNotifyHandler(notifySvc),
		api.WithUpdateHandler(updateMgr),
		api.WithSecurityHandler(securitySvc),
		api.WithStaticHandler(staticHandler),
	)
	updateMgr.StartPeriodicCheck(ctx)

	// If updater started this version during verification, keep maintenance mode until confirmed (spec 16.5 step 7)
	if st := updater.LoadState(layout.UpdateStateFile()); st.Maintenance {
		apiServer.SetMaintenance(true)
		go func() {
			ticker := time.NewTicker(1 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if !updater.LoadState(layout.UpdateStateFile()).Maintenance {
						apiServer.SetMaintenance(false)
						return
					}
				}
			}
		}()
	}

	// 7. Prepare optional TLS (auto self-signed cert or custom cert/key) and listen
	tlsCfg, certInfo, err := tlsutil.EnsureOrLoad(layout, cfg.Server.TLS)
	if err != nil {
		return fmt.Errorf("SSL/TLS の初期化に失敗しました: %w", err)
	}

	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return fmt.Errorf("待ち受けポート (%s) を開けませんでした: %w", cfg.Server.Listen, err)
	}
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}

	httpSrv := &http.Server{
		Handler:           apiServer,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
		TLSConfig:         tlsCfg,
	}

	scheme := "http"
	if tlsCfg != nil {
		scheme = "https"
	}
	localURL, lanURLs := buildDisplayURLs(cfg.Server.Listen, scheme)
	logger.Info("server", "otokuman サーバを起動しました", map[string]any{
		"listen":     cfg.Server.Listen,
		"local_url":  localURL,
		"lan_urls":   lanURLs,
		"public_url": cfg.Server.PublicURL,
		"tls_mode":   certInfo.Mode,
		"basic_lock": basicLock.IsEnabled(),
		"version":    version.Version,
		"auth_mode":  cfg.Auth.Mode,
		"data_dir":   layout.DataDir,
	})
	fmt.Printf("otokuman %s が起動しました\n", version.Version)
	fmt.Printf("  ローカル URL: %s\n", localURL)
	for _, u := range lanURLs {
		fmt.Printf("  LAN URL:      %s\n", u)
	}
	if tlsCfg != nil {
		fmt.Printf("  SSL/TLS:      有効 (%s: %s)\n", certInfo.Mode, certInfo.CertFile)
	}
	if basicLock.IsEnabled() {
		fmt.Printf("  パスワード:   ロック有効 (Basic 認証 / user=%s)\n", basicLock.Status().Username)
	}
	if cfg.Server.PublicURL != "" && cfg.Server.PublicURL != "https://vouchers.example.com" {
		fmt.Printf("  公開 URL:     %s\n", cfg.Server.PublicURL)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		logger.Info("server", "otokuman サーバを停止しました", nil)
		return nil
	case err := <-errCh:
		return err
	}
}

func runCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}
	layout, err := paths.Resolve()
	if err != nil {
		fmt.Fprintf(os.Stderr, "パス解決エラー: %v\n", err)
		return 1
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "設定読み込みエラー: %v\n", err)
		return 1
	}
	rep := check.Run(context.Background(), layout, cfg, clock.NewReal())
	rep.Print(os.Stdout)
	if !rep.OK {
		return 1
	}
	return 0
}

func runBackup(args []string) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}
	ctx := context.Background()
	clk := clock.NewReal()
	layout, err := paths.Resolve()
	if err != nil {
		fmt.Fprintf(os.Stderr, "パス解決エラー: %v\n", err)
		return 1
	}
	if err := layout.EnsureDataDirs(); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "設定読み込みエラー: %v\n", err)
		return 1
	}
	database, err := db.Open(layout.DBFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "DB オープンエラー: %v\n", err)
		return 1
	}
	defer database.Close()
	if _, _, err := database.Migrate(ctx, layout.BackupsDir(), clk); err != nil {
		fmt.Fprintf(os.Stderr, "DB マイグレーションエラー: %v\n", err)
		return 1
	}
	repository := repo.New(database, clk)
	mgr := backup.NewManager(layout, cfg, database, repository, clk, nil)
	res, err := mgr.Run(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "バックアップ失敗: %v\n", err)
		return 1
	}
	fmt.Printf("バックアップを作成・検証しました: %s (券: %d件, 画像: %d件)\n", res.Dir, res.Manifest.VoucherCount, len(res.Manifest.ImageHashes))
	if res.CopiedTo != "" {
		fmt.Printf("外部複製先: %s\n", res.CopiedTo)
	}
	return 0
}

func runSelfTest(args []string) int {
	fs := flag.NewFlagSet("selftest", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "検証する config.yaml のパス（任意）")
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}
	if err := updater.RunSelfTest(context.Background(), *cfgPath); err != nil {
		fmt.Fprintf(os.Stderr, "selftest 失敗: %v\n", err)
		return 1
	}
	fmt.Println("selftest: OK")
	return 0
}

func runUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "最新版の有無のみ確認する")
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}
	ctx := context.Background()
	clk := clock.NewReal()
	layout, err := paths.Resolve()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	if *checkOnly {
		mgr := updater.NewManager(layout, cfg, nil, nil, nil, clk, nil)
		st, err := mgr.Check(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "更新確認に失敗しました: %v\n", err)
			return 1
		}
		fmt.Printf("現在: %s / 最新: %s / 更新あり: %v\n", st.CurrentVersion, st.LatestVersion, st.UpdateAvailable)
		return 0
	}

	database, err := db.Open(layout.DBFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "DB オープン失敗: %v\n", err)
		return 1
	}
	defer database.Close()
	repository := repo.New(database, clk)
	bkMgr := backup.NewManager(layout, cfg, database, repository, clk, nil)
	mgr := updater.NewManager(layout, cfg, nil, bkMgr, nil, clk, nil)

	plan, _, err := mgr.PrepareAndApply(ctx, "manual_cli")
	if err != nil {
		fmt.Fprintf(os.Stderr, "更新適用に失敗しました: %v\n", err)
		return 1
	}
	fmt.Printf("バージョン %s への更新を updater サービスへ依頼しました。\n", plan.TargetVersion)
	return 0
}

func newWebappServiceConfig(userName string) *service.Config {
	cfg := &service.Config{
		Name:        webappServiceName,
		DisplayName: "otokuman 優待券管理アプリ",
		Description: "株主優待券・ポイント残高管理 Web アプリケーション",
		Arguments:   []string{"serve"},
	}
	if userName != "" {
		cfg.UserName = userName
	}
	return cfg
}

func runServiceControl(action string, args []string) int {
	fs := flag.NewFlagSet(action, flag.ContinueOnError)
	userName := fs.String("user", "", "サービス実行アカウント（任意）")
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}
	prg := &webappProgram{}
	svc, err := service.New(prg, newWebappServiceConfig(*userName))
	if err != nil {
		fmt.Fprintf(os.Stderr, "サービス設定エラー: %v\n", err)
		return 1
	}
	if err := service.Control(svc, action); err != nil {
		fmt.Fprintf(os.Stderr, "サービス操作 (%s) に失敗しました: %v\n", action, err)
		return 1
	}
	fmt.Printf("サービス (%s) の %s が完了しました。\n", webappServiceName, action)
	return 0
}

func runPasswd(args []string) int {
	fs := flag.NewFlagSet("passwd", flag.ContinueOnError)
	user := fs.String("user", "otokuman", "Basic 認証のユーザー名")
	password := fs.String("password", "", "設定するパスワード（6文字以上）")
	disable := fs.Bool("disable", false, "DB 保存されているパスワードロックを強制解除する（パスワード忘れ時の復旧用）")
	hashOnly := fs.Bool("hash", false, "config.yaml の auth.basic_password_hash に貼るハッシュ値を出力するのみ")
	if code := parseFlagsStrict(fs, args); code >= 0 {
		return code
	}

	if *hashOnly {
		if *password == "" {
			fmt.Fprintln(os.Stderr, "【エラー】--hash を使う場合は --password を指定してください。")
			return 2
		}
		h, err := auth.HashPassword(*password)
		if err != nil {
			fmt.Fprintf(os.Stderr, "【エラー】%v\n", err)
			return 1
		}
		fmt.Println(h)
		return 0
	}

	layout, err := paths.Resolve()
	if err != nil {
		fmt.Fprintf(os.Stderr, "パス解決エラー: %v\n", err)
		return 1
	}
	if err := layout.EnsureDataDirs(); err != nil {
		fmt.Fprintf(os.Stderr, "ディレクトリ初期化エラー: %v\n", err)
		return 1
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "設定読み込みエラー: %v\n", err)
		return 1
	}
	database, err := db.Open(layout.DBFile())
	if err != nil {
		fmt.Fprintf(os.Stderr, "DB オープンエラー: %v\n", err)
		return 1
	}
	defer database.Close()

	clk := clock.NewReal()
	ctx := context.Background()
	if _, _, err := database.Migrate(ctx, layout.BackupsDir(), clk); err != nil {
		fmt.Fprintf(os.Stderr, "DB マイグレーションエラー: %v\n", err)
		return 1
	}

	mgr := auth.NewBasicLockManager(cfg.Auth, database, clk)
	if *disable {
		if _, err := mgr.Disable(ctx, "", true); err != nil {
			fmt.Fprintf(os.Stderr, "パスワードロック解除エラー: %v\n", err)
			return 1
		}
		fmt.Println("パスワードロック (Basic 認証) を解除しました。反映のためサービスを再起動してください。")
		return 0
	}

	if *password == "" {
		fmt.Fprintln(os.Stderr, "【エラー】--password <パスワード> または --disable を指定してください。")
		return 2
	}
	st, err := mgr.SetPassword(ctx, *user, *password)
	if err != nil {
		fmt.Fprintf(os.Stderr, "パスワード設定エラー: %v\n", err)
		return 1
	}
	fmt.Printf("パスワードロック (Basic 認証) を設定しました (user=%s)。反映のためサービスを再起動してください。\n", st.Username)
	return 0
}

func buildDisplayURLs(listen, scheme string) (localURL string, lanURLs []string) {
	if scheme == "" {
		scheme = "http"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return scheme + "://" + listen + "/", nil
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		localURL = scheme + "://127.0.0.1:" + port + "/"
		if addrs, err := net.InterfaceAddrs(); err == nil {
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || (!ip4.IsPrivate() && !ip4.IsLinkLocalUnicast()) {
					continue
				}
				lanURLs = append(lanURLs, fmt.Sprintf("%s://%s:%s/", scheme, ip4.String(), port))
			}
		}
		return localURL, lanURLs
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/", nil
}

func printUsage() {
	fmt.Println("otokuman - 優待券・ポイント残高管理アプリ")
	fmt.Println("")
	fmt.Println("使い方:")
	fmt.Println("  otokuman [コマンド] [オプション]")
	fmt.Println("")
	fmt.Println("コマンド:")
	fmt.Println("  serve       Web サーバを起動する（既定。--dev-no-auth で開発時認証無効化）")
	fmt.Println("  check       設定・DB 整合性・SSL 証明書・Ollama 疎通・ディレクトリ権限を検査する")
	fmt.Println("  backup      DB と画像のバックアップを即時実行する")
	fmt.Println("  passwd      Basic 認証パスワードロックを設定・解除する（--user/--password/--disable/--hash）")
	fmt.Println("  update      最新版の確認と適用（--check で確認のみ、別名: upgrade）")
	fmt.Println("  selftest    更新前の自己診断を実行する")
	fmt.Println("  install     Windows サービスを登録する（--user で低権限アカウント指定可）")
	fmt.Println("  uninstall   Windows サービスを解除する")
	fmt.Println("  version     バージョンを表示する")
}
