package updater

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"otokuman/internal/backup"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/logging"
	"otokuman/internal/notify"
	"otokuman/internal/paths"
	"otokuman/internal/version"
)

// ServiceController abstracts stopping/starting the webapp OS service (or test process).
type ServiceController interface {
	Stop(ctx context.Context) error
	Start(ctx context.Context) error
}

// HealthChecker probes the newly started webapp's /healthz endpoint.
type HealthChecker func(ctx context.Context) error

// BusyChecker returns true if webapp currently has active OCR or write transactions.
type BusyChecker func(ctx context.Context) bool

// DiskSpaceChecker verifies sufficient free disk space before nightly auto-apply.
type DiskSpaceChecker func(dir string, minBytes uint64) error

// ResultNotifier sends update audit notifications via Webhook without secrets.
type ResultNotifier func(ctx context.Context, text string)

// Daemon is the independent updater service that owns service stop, binary replacement,
// health monitoring, automatic rollback (including DB restore), and nightly Stable auto-apply.
type Daemon struct {
	layout     paths.Layout
	cfg        *config.Config
	svcCtrl    ServiceController
	client     *ReleaseClient
	clk        clock.Clock
	logger     *logging.Logger
	pubKey     string
	currentVer string
	goos       string
	goarch     string
	ipcAddr    string

	healthCheck   HealthChecker
	healthPollInt time.Duration
	selfTester    SelfTester
	busyChecker   BusyChecker
	busyWaitMax   time.Duration
	diskChecker   DiskSpaceChecker
	notifier      ResultNotifier
	backupRunner  func(ctx context.Context) (string, error)

	running atomic.Bool
	mu      sync.Mutex
}

type DaemonOption func(*Daemon)

func WithDaemonPublicKey(pk string) DaemonOption { return func(d *Daemon) { d.pubKey = pk } }
func WithDaemonCurrentVer(v string) DaemonOption { return func(d *Daemon) { d.currentVer = v } }
func WithDaemonPlatform(osName, arch string) DaemonOption {
	return func(d *Daemon) { d.goos = osName; d.goarch = arch }
}
func WithDaemonIPCAddr(addr string) DaemonOption { return func(d *Daemon) { d.ipcAddr = addr } }
func WithDaemonHealthChecker(fn HealthChecker) DaemonOption {
	return func(d *Daemon) { d.healthCheck = fn }
}
func WithDaemonHealthPollInterval(iv time.Duration) DaemonOption {
	return func(d *Daemon) { d.healthPollInt = iv }
}
func WithDaemonSelfTester(fn SelfTester) DaemonOption {
	return func(d *Daemon) { d.selfTester = fn }
}
func WithDaemonBusyChecker(fn BusyChecker, maxWait time.Duration) DaemonOption {
	return func(d *Daemon) { d.busyChecker = fn; d.busyWaitMax = maxWait }
}
func WithDaemonDiskChecker(fn DiskSpaceChecker) DaemonOption {
	return func(d *Daemon) { d.diskChecker = fn }
}
func WithDaemonNotifier(fn ResultNotifier) DaemonOption {
	return func(d *Daemon) { d.notifier = fn }
}
func WithDaemonBackupRunner(fn func(context.Context) (string, error)) DaemonOption {
	return func(d *Daemon) { d.backupRunner = fn }
}

func NewDaemon(
	layout paths.Layout,
	cfg *config.Config,
	svcCtrl ServiceController,
	client *ReleaseClient,
	clk clock.Clock,
	logger *logging.Logger,
	opts ...DaemonOption,
) *Daemon {
	if clk == nil {
		clk = clock.NewReal()
	}
	if client == nil {
		client = NewReleaseClient()
	}
	d := &Daemon{
		layout:        layout,
		cfg:           cfg,
		svcCtrl:       svcCtrl,
		client:        client,
		clk:           clk,
		logger:        logger,
		pubKey:        version.UpdatePubKey,
		currentVer:    version.Version,
		goos:          runtime.GOOS,
		goarch:        runtime.GOARCH,
		ipcAddr:       DefaultIPCAddr(layout.DataDir),
		healthPollInt: 1 * time.Second,
		selfTester:    DefaultSelfTester,
		busyWaitMax:   3 * time.Minute,
	}
	d.healthCheck = d.defaultHealthCheck
	for _, o := range opts {
		o(d)
	}
	return d
}

func (d *Daemon) defaultHealthCheck(ctx context.Context) error {
	c := &http.Client{Timeout: 3 * time.Second}
	scheme := "http"
	if d.cfg.Server.TLS.Enabled {
		scheme = "https"
		// Loopback health check only: allow self-signed certificates on 127.0.0.1.
		c.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
	}
	target := d.cfg.Server.Listen
	if host, port, err := net.SplitHostPort(target); err == nil {
		if host == "" || host == "0.0.0.0" || host == "::" {
			target = net.JoinHostPort("127.0.0.1", port)
		}
	}
	url := scheme + "://" + target + "/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// Serve starts the restricted IPC listener for incoming update requests.
func (d *Daemon) Serve(ctx context.Context) error {
	ln, err := listenIPC(d.ipcAddr)
	if err != nil {
		return fmt.Errorf("updater IPC リスナーの起動に失敗しました: %w", err)
	}
	return ServeIPCListener(ctx, ln, d.handleIPC)
}

func (d *Daemon) handleIPC(ctx context.Context, req IPCRequest) IPCResponse {
	switch req.Action {
	case IPCActionPing:
		return IPCResponse{OK: true, Status: "ready"}
	case IPCActionApply:
		if strings.TrimSpace(req.PlanPath) == "" {
			return IPCResponse{OK: false, Error: "plan_path が指定されていません"}
		}
		// Security: ensure plan_path resides strictly inside DATA_DIR/update/
		absPlan, err := filepath.Abs(req.PlanPath)
		if err != nil {
			return IPCResponse{OK: false, Error: "plan_path が不正です"}
		}
		rel, err := filepath.Rel(d.layout.UpdateDir(), absPlan)
		if err != nil || strings.HasPrefix(rel, "..") {
			return IPCResponse{OK: false, Error: "DATA_DIR/update 以外の更新計画は拒否されました"}
		}
		if err := d.ExecutePlan(ctx, absPlan); err != nil {
			return IPCResponse{OK: false, Status: "failed", Error: err.Error()}
		}
		return IPCResponse{OK: true, Status: "committed", Message: "更新を確定しました"}
	default:
		// Strictly reject unknown actions (no arbitrary command execution!)
		return IPCResponse{OK: false, Error: fmt.Sprintf("許可されていない操作です: %q", req.Action)}
	}
}

// ExecutePlan implements spec section 16.5 steps 6–8:
// Re-verify signature & checksum -> stop service -> swap binary -> start service ->
// wait /healthz -> commit OR automatic rollback (old binary + pre-update DB).
func (d *Daemon) ExecutePlan(ctx context.Context, planPath string) error {
	if !d.running.CompareAndSwap(false, true) {
		return ErrUpdateInProgress
	}
	defer d.running.Store(false)

	plan, err := LoadPlan(planPath)
	if err != nil {
		return fmt.Errorf("更新計画の読み込みに失敗しました: %w", err)
	}

	// Independent re-verification of Ed25519 signature and SHA-256 (defense in depth!)
	if err := VerifyArtifactFiles(plan.ZipPath, plan.AssetName, plan.ChecksumsPath, plan.SigPath, d.pubKey); err != nil {
		d.recordAuditAndNotify(ctx, "failed", plan.TargetVersion, "署名またはチェックサム再検証失敗: "+err.Error())
		return err
	}

	// Extract verified webapp binary (never touches updater itself)
	extractDir := filepath.Join(d.layout.UpdateDir(), "apply-"+sanitizeTag(plan.TargetVersion))
	_ = os.RemoveAll(extractDir)
	newBin, err := ExtractWebappBinaryFromZip(plan.ZipPath, extractDir, d.goos)
	if err != nil {
		d.recordAuditAndNotify(ctx, "failed", plan.TargetVersion, "ZIP 展開失敗: "+err.Error())
		return err
	}

	targetBin := d.webappBinaryPath()
	rollbackDir := filepath.Join(d.layout.UpdateDir(), "rollback")
	if err := os.MkdirAll(rollbackDir, 0o700); err != nil {
		return err
	}
	oldBinBackup := filepath.Join(rollbackDir, filepath.Base(targetBin)+".old")

	// Set verifying + maintenance state so newly launched binary stays read-only until confirmed
	st := LoadState(d.layout.UpdateStateFile())
	st.Status = "verifying"
	st.Maintenance = true
	st.TargetVersion = plan.TargetVersion
	_ = SaveState(d.layout.UpdateStateFile(), st)

	// Step 6: Stop webapp service
	if err := d.svcCtrl.Stop(ctx); err != nil {
		st.Status = "failed"
		st.Maintenance = false
		_ = SaveState(d.layout.UpdateStateFile(), st)
		d.recordAuditAndNotify(ctx, "failed", plan.TargetVersion, "サービス停止に失敗: "+err.Error())
		return fmt.Errorf("webapp サービスの停止に失敗しました: %w", err)
	}

	// Backup existing binary & install new binary
	if err := copyBinary(targetBin, oldBinBackup); err != nil {
		_ = d.svcCtrl.Start(ctx)
		st.Status = "failed"
		st.Maintenance = false
		_ = SaveState(d.layout.UpdateStateFile(), st)
		return fmt.Errorf("旧バイナリの退避に失敗しました: %w", err)
	}
	if err := swapBinary(newBin, targetBin); err != nil {
		_ = swapBinary(oldBinBackup, targetBin)
		_ = d.svcCtrl.Start(ctx)
		st.Status = "failed"
		st.Maintenance = false
		_ = SaveState(d.layout.UpdateStateFile(), st)
		return fmt.Errorf("新バイナリの配置に失敗しました: %w", err)
	}

	// Step 7: Start new webapp service and monitor /healthz
	startErr := d.svcCtrl.Start(ctx)
	var healthErr error
	if startErr == nil {
		healthErr = d.waitHealthy(ctx)
	}

	if startErr == nil && healthErr == nil {
		// Step 8a: Commit update, sync control script & Windows tray helper in INSTALL_DIR, and clear maintenance mode
		if newCtl, ok, ctlErr := ExtractControlScriptFromZip(plan.ZipPath, extractDir, d.goos); ctlErr == nil && ok {
			dstCtl := filepath.Join(d.layout.InstallDir, ControlScriptName(d.goos))
			_ = swapBinary(newCtl, dstCtl)
		}
		if newTray, ok, trayErr := ExtractTrayBinaryFromZip(plan.ZipPath, extractDir, d.goos); trayErr == nil && ok {
			dstTray := filepath.Join(d.layout.InstallDir, "otokuman-tray.exe")
			_ = swapBinary(newTray, dstTray)
		}

		d.mu.Lock()
		d.currentVer = plan.TargetVersion
		d.mu.Unlock()

		st.Status = "committed"
		st.Maintenance = false
		st.CurrentVersion = plan.TargetVersion
		st.LastApplyAt = d.clk.NowRFC3339()
		st.LastResult = fmt.Sprintf("成功 (%s → %s)", plan.FromVersion, plan.TargetVersion)
		_ = SaveState(d.layout.UpdateStateFile(), st)

		d.recordAuditAndNotify(ctx, "committed", plan.TargetVersion, st.LastResult)
		return nil
	}

	// Step 8b: Rollback! Stop failed service -> restore old binary + pre-update DB -> restart
	reason := ""
	if startErr != nil {
		reason = "新版起動失敗: " + startErr.Error()
	} else {
		reason = "ヘルスチェック失敗: " + healthErr.Error()
	}

	_ = d.svcCtrl.Stop(ctx)
	if rbErr := swapBinary(oldBinBackup, targetBin); rbErr != nil {
		d.recordAuditAndNotify(ctx, "failed", plan.TargetVersion, "ロールバック失敗（旧バイナリ復元エラー）: "+rbErr.Error())
		return fmt.Errorf("更新失敗かつ旧バイナリの復元に失敗しました: %w", rbErr)
	}
	if plan.BackupDir != "" {
		if dbRbErr := backup.Restore(ctx, plan.BackupDir, d.layout.DataDir); dbRbErr != nil {
			d.recordAuditAndNotify(ctx, "failed", plan.TargetVersion, "ロールバック失敗（DB 復元エラー）: "+dbRbErr.Error())
			return fmt.Errorf("更新失敗かつ DB 復元に失敗しました: %w", dbRbErr)
		}
	}

	st.Status = "rolled_back"
	st.Maintenance = false
	st.CurrentVersion = plan.FromVersion
	st.LastApplyAt = d.clk.NowRFC3339()
	st.LastResult = fmt.Sprintf("ロールバック完了 (%s へ復旧 / 理由: %s)", plan.FromVersion, reason)
	_ = SaveState(d.layout.UpdateStateFile(), st)

	if restartErr := d.svcCtrl.Start(ctx); restartErr != nil {
		d.recordAuditAndNotify(ctx, "rolled_back", plan.TargetVersion, st.LastResult+" / 再起動エラー: "+restartErr.Error())
		return fmt.Errorf("ロールバック後の旧版再起動に失敗しました: %w", restartErr)
	}

	d.recordAuditAndNotify(ctx, "rolled_back", plan.TargetVersion, st.LastResult)
	return fmt.Errorf("更新に失敗したため旧版 %s へ自動ロールバックしました (%s)", plan.FromVersion, reason)
}

func (d *Daemon) waitHealthy(ctx context.Context) error {
	timeout := time.Duration(d.cfg.Update.HealthTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	deadline := time.Now().Add(timeout)
	poll := d.healthPollInt
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}

	var lastErr error
	for {
		if err := d.healthCheck(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("タイムアウト (%v): %w", timeout, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// RunAutoApplyCheck evaluates and executes the nightly Stable auto-apply workflow (spec section 16.4).
// Returns (outcome, error) where outcome is one of: "disabled", "not_due", "already_ran",
// "no_update", "deferred_backup", "deferred_disk", "deferred_busy", "applied", "rolled_back", "failed".
func (d *Daemon) RunAutoApplyCheck(ctx context.Context) (string, error) {
	if !d.cfg.Update.AutoApply {
		return "disabled", nil
	}
	// Spec 16.3 & 16.4: auto-apply ONLY for Stable channel
	if d.cfg.Update.Channel != "stable" || d.cfg.Update.ApplyChannel != "stable" {
		return "disabled", nil
	}

	now := d.clk.Now()
	today := now.Format("2006-01-02")

	// Check if within [apply_time, apply_time + catch_up_hours] window today
	schedTime, err := parseTodayTime(now, d.cfg.Update.ApplyTime)
	if err != nil {
		return "failed", err
	}
	catchUpEnd := schedTime.Add(time.Duration(d.cfg.Update.CatchUpHours) * time.Hour)
	if now.Before(schedTime) || now.After(catchUpEnd) {
		return "not_due", nil
	}

	// Ensure at most one auto-apply attempt per day
	st := LoadState(d.layout.UpdateStateFile())
	if st.LastAutoRunDate == today {
		return "already_ran", nil
	}

	// Check latest Stable release
	rel, err := d.client.CheckLatest(ctx, "stable", d.goos, d.goarch)
	if err != nil {
		return "failed", err
	}
	d.mu.Lock()
	curVer := d.currentVer
	d.mu.Unlock()

	if rel.Prerelease {
		return "no_update", nil
	}
	sv, err := ParseSemVer(rel.TagName)
	if err != nil || sv.IsPrerelease() {
		return "no_update", nil
	}
	newer, err := IsNewer(rel.TagName, curVer)
	if err != nil || !newer {
		st.LastAutoRunDate = today
		st.LastResult = "自動更新確認: 最新版です (" + curVer + ")"
		_ = SaveState(d.layout.UpdateStateFile(), st)
		return "no_update", nil
	}

	// Mandatory prerequisite #1: verified backup completed today at/after backup.time (03:00 JST)
	backupCutoff, err := parseTodayTime(now, d.cfg.Backup.Time)
	if err != nil {
		backupCutoff = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, clock.JST())
	}
	verifiedBkDir, _, err := backup.LatestVerifiedSince(ctx, d.layout.BackupsDir(), backupCutoff)
	if err != nil || verifiedBkDir == "" {
		msg := "当日の検証済みバックアップが未完了のため夜間自動更新を見送りました"
		d.recordAuditAndNotify(ctx, "deferred", rel.TagName, msg)
		return "deferred_backup", nil
	}

	// Mandatory prerequisite #2: sufficient free disk space (>= 200MB)
	if d.diskChecker != nil {
		if err := d.diskChecker(d.layout.DataDir, 200*1024*1024); err != nil {
			msg := "ディスク空き容量不足のため夜間自動更新を見送りました: " + err.Error()
			d.recordAuditAndNotify(ctx, "deferred", rel.TagName, msg)
			return "deferred_disk", nil
		}
	}

	// Mandatory prerequisite #3: wait for active OCR / writes; defer if busy beyond limit
	if d.busyChecker != nil {
		waitDeadline := time.Now().Add(d.busyWaitMax)
		for d.busyChecker(ctx) {
			if time.Now().After(waitDeadline) {
				msg := "OCR または書き込み処理が継続中のため本日の夜間自動更新を見送りました"
				d.recordAuditAndNotify(ctx, "deferred", rel.TagName, msg)
				return "deferred_busy", nil
			}
			select {
			case <-ctx.Done():
				return "deferred_busy", ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	// Prevent concurrent execution across auto-apply and manual IPC
	if d.running.Load() {
		return "deferred_busy", ErrUpdateInProgress
	}

	// Mark today's attempt
	st.LastAutoRunDate = today
	_ = SaveState(d.layout.UpdateStateFile(), st)

	// Run full download -> verify -> selftest -> fresh backup (optional) -> ExecutePlan
	stageDir := filepath.Join(d.layout.UpdateDir(), "auto-"+sanitizeTag(rel.TagName))
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return "failed", err
	}
	zipPath := filepath.Join(stageDir, rel.ZipAsset.Name)
	checksumsPath := filepath.Join(stageDir, "checksums.txt")
	sigPath := filepath.Join(stageDir, "checksums.txt.sig")

	if err := d.client.DownloadTo(ctx, rel.Checksums.BrowserDownloadURL, checksumsPath, 1<<20); err != nil {
		d.recordAuditAndNotify(ctx, "failed", rel.TagName, "checksums 取得失敗: "+err.Error())
		return "failed", err
	}
	if err := d.client.DownloadTo(ctx, rel.ChecksumsSig.BrowserDownloadURL, sigPath, 1<<16); err != nil {
		d.recordAuditAndNotify(ctx, "failed", rel.TagName, "署名ファイル取得失敗: "+err.Error())
		return "failed", err
	}
	if err := d.client.DownloadTo(ctx, rel.ZipAsset.BrowserDownloadURL, zipPath, 200<<20); err != nil {
		d.recordAuditAndNotify(ctx, "failed", rel.TagName, "ZIP 取得失敗: "+err.Error())
		return "failed", err
	}
	if err := VerifyArtifactFiles(zipPath, rel.ZipAsset.Name, checksumsPath, sigPath, d.pubKey); err != nil {
		d.recordAuditAndNotify(ctx, "failed", rel.TagName, "署名/ハッシュ検証失敗: "+err.Error())
		return "failed", err
	}

	extractDir := filepath.Join(stageDir, "selftest")
	newBin, err := ExtractWebappBinaryFromZip(zipPath, extractDir, d.goos)
	if err != nil {
		d.recordAuditAndNotify(ctx, "failed", rel.TagName, "ZIP 展開失敗: "+err.Error())
		return "failed", err
	}
	if d.selfTester != nil {
		if err := d.selfTester(ctx, newBin, d.layout.ConfigFile()); err != nil {
			d.recordAuditAndNotify(ctx, "failed", rel.TagName, "事前試験失敗: "+err.Error())
			return "failed", err
		}
	}

	bkDir := verifiedBkDir
	if d.backupRunner != nil {
		if freshDir, err := d.backupRunner(ctx); err == nil && freshDir != "" {
			bkDir = freshDir
		}
	}

	planPath := filepath.Join(d.layout.UpdateDir(), "auto-plan.json")
	if err := SavePlan(planPath, UpdatePlan{
		TargetVersion: rel.TagName,
		FromVersion:   curVer,
		AssetName:     rel.ZipAsset.Name,
		ZipPath:       zipPath,
		ChecksumsPath: checksumsPath,
		SigPath:       sigPath,
		BackupDir:     bkDir,
		CreatedAt:     d.clk.NowRFC3339(),
		Trigger:       "auto_nightly",
	}); err != nil {
		return "failed", err
	}

	if err := d.ExecutePlan(ctx, planPath); err != nil {
		if LoadState(d.layout.UpdateStateFile()).Status == "rolled_back" {
			return "rolled_back", err
		}
		return "failed", err
	}
	return "applied", nil
}

// StartAutoApplyScheduler periodically triggers RunAutoApplyCheck inside the updater service.
func (d *Daemon) StartAutoApplyScheduler(ctx context.Context) {
	go func() {
		// Immediate catch-up check after short settle
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
			_, _ = d.RunAutoApplyCheck(ctx)
		}

		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = d.RunAutoApplyCheck(ctx)
			}
		}
	}()
}

func (d *Daemon) recordAuditAndNotify(ctx context.Context, outcome, targetVer, reason string) {
	ts := d.clk.NowRFC3339()
	if d.logger != nil {
		d.logger.Audit("updater", "アップデート結果", map[string]any{
			"outcome": outcome,
			"version": targetVer,
			"reason":  reason,
			"time":    ts,
		})
	}
	if !d.cfg.Update.NotifyResult {
		return
	}
	// Notification NEVER contains voucher info, secrets, or tokens; failure NEVER affects update result (spec 16.4)
	msg := fmt.Sprintf("【otokuman 更新結果】%s\nバージョン: %s\n結果: %s\n時刻: %s", outcomeLabelJP(outcome), targetVer, reason, ts)
	if d.notifier != nil {
		d.notifier(ctx, msg)
		return
	}
	// Default: send directly via WebhookSender to enabled destinations
	sender := notify.NewWebhookSender(d.cfg.Notify.RequestTimeoutSec)
	for _, dest := range d.cfg.Notify.Destinations {
		if !dest.Enabled || sender.LookupURL(dest.Env) == "" {
			continue
		}
		_ = sender.Send(ctx, dest, msg)
	}
}

func outcomeLabelJP(o string) string {
	switch o {
	case "committed":
		return "更新完了"
	case "rolled_back":
		return "ロールバック完了"
	case "deferred":
		return "見送り"
	default:
		return "更新失敗"
	}
}

func (d *Daemon) webappBinaryPath() string {
	if d.goos == "windows" {
		return filepath.Join(d.layout.InstallDir, "otokuman.exe")
	}
	return filepath.Join(d.layout.InstallDir, "otokuman")
}

func parseTodayTime(now time.Time, hhmm string) (time.Time, error) {
	jstNow := now.In(clock.JST())
	t, err := time.ParseInLocation("2006-01-02 15:04", jstNow.Format("2006-01-02")+" "+hhmm, clock.JST())
	if err != nil {
		return time.Time{}, err
	}
	return t, nil
}

func copyBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func swapBinary(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := copyBinary(src, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		// On Windows, renaming over an existing file can fail; try direct remove,
		// and if the target exe is running (e.g. otokuman-tray.exe), rename it aside to .old first.
		if rmErr := os.Remove(dst); rmErr != nil {
			oldAside := dst + ".old"
			_ = os.Remove(oldAside)
			_ = os.Rename(dst, oldAside)
		}
		if err2 := os.Rename(tmp, dst); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}
