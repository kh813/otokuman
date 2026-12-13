package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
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
	"otokuman/internal/paths"
	"otokuman/internal/version"
)

var (
	ErrUpdateInProgress = errors.New("アップデート処理がすでに実行中です")
	ErrNoUpdate         = errors.New("適用可能な新しいバージョンはありません")
)

// SelfTester runs `selftest` on the extracted new binary before stopping the current service.
type SelfTester func(ctx context.Context, binaryPath, configPath string) error

// DefaultSelfTester invokes `<newBinary> selftest --config <configPath>`.
func DefaultSelfTester(ctx context.Context, binaryPath, configPath string) error {
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, binaryPath, "selftest", "--config", configPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("新版の事前試験 (selftest) に失敗しました: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// MaintenanceSetter toggles maintenance mode (503 for writes) on the running HTTP server.
type MaintenanceSetter interface {
	SetMaintenance(bool)
}

type StatusResponse struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	Channel         string `json:"channel"`
	AutoApply       bool   `json:"auto_apply"`
	ApplyTime       string `json:"apply_time"`
	InProgress      bool   `json:"in_progress"`
	LastCheckAt     string `json:"last_check_at,omitempty"`
	LastResult      string `json:"last_result,omitempty"`
}

// Manager runs inside webapp to check for updates, download/verify/selftest/backup,
// and delegate executable replacement to the independent updater service via IPC.
// Webapp NEVER replaces its own executable (spec 16.1 & 16.5).
type Manager struct {
	layout       paths.Layout
	cfg          *config.Config
	client       *ReleaseClient
	backupMgr    *backup.Manager
	maint        MaintenanceSetter
	clk          clock.Clock
	logger       *logging.Logger
	ipcAddr      string
	pubKey       string
	currentVer   string
	goos         string
	goarch       string
	selfTester   SelfTester
	ipcRequester func(ctx context.Context, addr string, req IPCRequest) (*IPCResponse, error)

	applying atomic.Bool

	mu          sync.RWMutex
	lastRelease *ReleaseInfo
	lastCheckAt string
}

type ManagerOption func(*Manager)

func WithCurrentVersion(v string) ManagerOption {
	return func(m *Manager) { m.currentVer = v }
}

func WithPublicKey(pk string) ManagerOption {
	return func(m *Manager) { m.pubKey = pk }
}

func WithPlatform(goos, goarch string) ManagerOption {
	return func(m *Manager) { m.goos = goos; m.goarch = goarch }
}

func WithIPCAddr(addr string) ManagerOption {
	return func(m *Manager) { m.ipcAddr = addr }
}

func WithSelfTester(fn SelfTester) ManagerOption {
	return func(m *Manager) { m.selfTester = fn }
}

func WithIPCRequester(fn func(context.Context, string, IPCRequest) (*IPCResponse, error)) ManagerOption {
	return func(m *Manager) { m.ipcRequester = fn }
}

func NewManager(
	layout paths.Layout,
	cfg *config.Config,
	client *ReleaseClient,
	backupMgr *backup.Manager,
	maint MaintenanceSetter,
	clk clock.Clock,
	logger *logging.Logger,
	opts ...ManagerOption,
) *Manager {
	if clk == nil {
		clk = clock.NewReal()
	}
	if client == nil {
		client = NewReleaseClient()
	}
	m := &Manager{
		layout:       layout,
		cfg:          cfg,
		client:       client,
		backupMgr:    backupMgr,
		maint:        maint,
		clk:          clk,
		logger:       logger,
		ipcAddr:      DefaultIPCAddr(layout.DataDir),
		pubKey:       version.UpdatePubKey,
		currentVer:   version.Version,
		goos:         runtime.GOOS,
		goarch:       runtime.GOARCH,
		selfTester:   DefaultSelfTester,
		ipcRequester: SendIPC,
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

// StartPeriodicCheck checks 5 minutes after startup and every check_interval_hours thereafter (spec 16.3).
func (m *Manager) StartPeriodicCheck(ctx context.Context) {
	if !m.cfg.Update.CheckEnabled {
		return
	}
	interval := time.Duration(m.cfg.Update.CheckIntervalHours) * time.Hour
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	go func() {
		initTimer := time.NewTimer(5 * time.Minute)
		defer initTimer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			_, _ = m.Check(ctx)
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = m.Check(ctx)
			}
		}
	}()
}

// Check queries GitHub Releases and determines whether a strictly newer version exists.
func (m *Manager) Check(ctx context.Context) (*StatusResponse, error) {
	rel, err := m.client.CheckLatest(ctx, m.cfg.Update.Channel, m.goos, m.goarch)
	if err != nil {
		return nil, err
	}

	nowStr := m.clk.NowRFC3339()
	m.mu.Lock()
	if !rel.NotModified || m.lastRelease == nil {
		m.lastRelease = rel
	}
	m.lastCheckAt = nowStr
	m.mu.Unlock()

	st := LoadState(m.layout.UpdateStateFile())
	st.LastCheckAt = nowStr
	if rel.TagName != "" {
		st.LatestVersion = rel.TagName
	}
	_ = SaveState(m.layout.UpdateStateFile(), st)

	return m.Status(), nil
}

// Status returns the current cached update status.
func (m *Manager) Status() *StatusResponse {
	st := LoadState(m.layout.UpdateStateFile())
	m.mu.RLock()
	rel := m.lastRelease
	lastCheck := m.lastCheckAt
	m.mu.RUnlock()

	latest := st.LatestVersion
	if rel != nil && rel.TagName != "" {
		latest = rel.TagName
	}
	if lastCheck == "" {
		lastCheck = st.LastCheckAt
	}

	available := false
	if latest != "" {
		if newer, err := IsNewer(latest, m.currentVer); err == nil && newer {
			// Guard: if channel is stable, never mark prerelease as available
			if sv, err := ParseSemVer(latest); err == nil {
				if m.cfg.Update.Channel == "prerelease" || !sv.IsPrerelease() {
					available = true
				}
			}
		}
	}

	return &StatusResponse{
		CurrentVersion:  m.currentVer,
		LatestVersion:   latest,
		UpdateAvailable: available,
		Channel:         m.cfg.Update.Channel,
		AutoApply:       m.cfg.Update.AutoApply,
		ApplyTime:       m.cfg.Update.ApplyTime,
		InProgress:      m.applying.Load(),
		LastCheckAt:     lastCheck,
		LastResult:      st.LastResult,
	}
}

// PrepareAndApply runs steps 1–6 of spec section 16.5:
// lock -> maintenance 503 -> download -> signature+SHA256 verify -> extract+selftest -> pre-backup -> IPC to updater.
func (m *Manager) PrepareAndApply(ctx context.Context, trigger string) (*UpdatePlan, *IPCResponse, error) {
	if !m.applying.CompareAndSwap(false, true) {
		return nil, nil, ErrUpdateInProgress
	}

	// Track whether handoff to updater succeeded; if not, release maintenance & lock cleanly.
	handedOff := false
	defer func() {
		if !handedOff {
			if m.maint != nil {
				m.maint.SetMaintenance(false)
			}
			m.applying.Store(false)
		}
	}()

	// Step 1: Enter maintenance mode (all state-changing API requests -> 503)
	if m.maint != nil {
		m.maint.SetMaintenance(true)
	}

	// Re-fetch latest release for current channel
	rel, err := m.client.CheckLatest(ctx, m.cfg.Update.Channel, m.goos, m.goarch)
	if err != nil {
		return nil, nil, err
	}
	if rel.NotModified {
		m.mu.RLock()
		if m.lastRelease != nil {
			rel = m.lastRelease
		}
		m.mu.RUnlock()
	}

	// Ensure strictly newer SemVer and channel compliance
	newer, err := IsNewer(rel.TagName, m.currentVer)
	if err != nil || !newer {
		return nil, nil, ErrNoUpdate
	}
	if m.cfg.Update.Channel == "stable" {
		if sv, err := ParseSemVer(rel.TagName); err != nil || sv.IsPrerelease() || rel.Prerelease {
			return nil, nil, ErrNoUpdate
		}
	}

	// Step 2: Download ZIP, checksums.txt, checksums.txt.sig to isolated staging directory
	stageDir := filepath.Join(m.layout.UpdateDir(), "staging-"+sanitizeTag(rel.TagName))
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return nil, nil, err
	}

	zipPath := filepath.Join(stageDir, rel.ZipAsset.Name)
	checksumsPath := filepath.Join(stageDir, "checksums.txt")
	sigPath := filepath.Join(stageDir, "checksums.txt.sig")

	if err := m.client.DownloadTo(ctx, rel.Checksums.BrowserDownloadURL, checksumsPath, 1<<20); err != nil {
		return nil, nil, err
	}
	if err := m.client.DownloadTo(ctx, rel.ChecksumsSig.BrowserDownloadURL, sigPath, 1<<16); err != nil {
		return nil, nil, err
	}
	if err := m.client.DownloadTo(ctx, rel.ZipAsset.BrowserDownloadURL, zipPath, 200<<20); err != nil {
		return nil, nil, err
	}

	// Step 3: Mandatory Ed25519 signature verification & SHA-256 verification
	if err := VerifyArtifactFiles(zipPath, rel.ZipAsset.Name, checksumsPath, sigPath, m.pubKey); err != nil {
		return nil, nil, err
	}

	// Step 4: Extract and run selftest on the new binary
	extractDir := filepath.Join(stageDir, "extracted")
	newBinPath, err := ExtractWebappBinaryFromZip(zipPath, extractDir, m.goos)
	if err != nil {
		return nil, nil, err
	}
	if m.selfTester != nil {
		if err := m.selfTester(ctx, newBinPath, m.layout.ConfigFile()); err != nil {
			return nil, nil, err
		}
	}

	// Step 5: Pre-update verified backup of DB + images
	backupDir := ""
	if m.backupMgr != nil {
		bkRes, err := m.backupMgr.Run(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("更新前バックアップに失敗しました: %w", err)
		}
		backupDir = bkRes.Dir
	}

	// Step 6: Write plan.json and send fixed IPC request to independent updater service
	plan := UpdatePlan{
		TargetVersion: rel.TagName,
		FromVersion:   m.currentVer,
		AssetName:     rel.ZipAsset.Name,
		ZipPath:       zipPath,
		ChecksumsPath: checksumsPath,
		SigPath:       sigPath,
		BackupDir:     backupDir,
		CreatedAt:     m.clk.NowRFC3339(),
		Trigger:       trigger,
	}
	planPath := filepath.Join(m.layout.UpdateDir(), "plan.json")
	if err := SavePlan(planPath, plan); err != nil {
		return nil, nil, fmt.Errorf("更新計画の保存に失敗しました: %w", err)
	}

	if m.logger != nil {
		m.logger.Audit("update", "updater サービスへ更新適用を依頼します", map[string]any{
			"from":    m.currentVer,
			"to":      rel.TagName,
			"trigger": trigger,
		})
	}

	resp, err := m.ipcRequester(ctx, m.ipcAddr, IPCRequest{
		Action:   IPCActionApply,
		PlanPath: planPath,
	})
	if err != nil {
		return nil, nil, err
	}
	if !resp.OK {
		return nil, resp, fmt.Errorf("updater が更新要求を拒否しました: %s", resp.Error)
	}

	handedOff = true
	return &plan, resp, nil
}

// VerifyArtifactFiles verifies Ed25519 signature of checksums.txt and SHA-256 of zipPath.
func VerifyArtifactFiles(zipPath, assetName, checksumsPath, sigPath, pubKey string) error {
	checksumsBytes, err := os.ReadFile(checksumsPath)
	if err != nil {
		return fmt.Errorf("checksums.txt の読み込みに失敗しました: %w", err)
	}
	sigBytes, err := os.ReadFile(sigPath)
	if err != nil {
		return fmt.Errorf("checksums.txt.sig の読み込みに失敗しました: %w", err)
	}
	if err := VerifyChecksumsSignature(checksumsBytes, sigBytes, pubKey); err != nil {
		return err
	}
	sums := ParseChecksums(checksumsBytes)
	expectedHash, ok := sums[assetName]
	if !ok {
		return fmt.Errorf("checksums.txt に %s のハッシュが含まれていません", assetName)
	}
	return VerifyFileSHA256(zipPath, expectedHash)
}

// --- HTTP Handlers (implementing api.UpdateHandler) ---

func (m *Manager) HandleStatus(w http.ResponseWriter, r *http.Request) {
	writeUpdateJSON(w, http.StatusOK, m.Status())
}

func (m *Manager) HandleCheck(w http.ResponseWriter, r *http.Request) {
	st, err := m.Check(r.Context())
	if err != nil {
		writeUpdateError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeUpdateJSON(w, http.StatusOK, st)
}

func (m *Manager) HandleApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm bool `json:"confirm"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	if !body.Confirm {
		writeUpdateError(w, http.StatusBadRequest, "更新適用には確認ダイアログの同意 (confirm: true) が必要です。")
		return
	}

	plan, _, err := m.PrepareAndApply(r.Context(), "manual_ui")
	if err != nil {
		switch {
		case errors.Is(err, ErrUpdateInProgress):
			writeUpdateError(w, http.StatusConflict, err.Error())
		case errors.Is(err, ErrNoUpdate):
			writeUpdateError(w, http.StatusBadRequest, err.Error())
		default:
			writeUpdateError(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	writeUpdateJSON(w, http.StatusAccepted, map[string]any{
		"accepted":       true,
		"target_version": plan.TargetVersion,
		"message":        fmt.Sprintf("バージョン %s への更新を開始しました。再起動完了までお待ちください。", plan.TargetVersion),
	})
}

func sanitizeTag(t string) string {
	var b strings.Builder
	for _, r := range t {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func writeUpdateJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeUpdateError(w http.ResponseWriter, status int, msg string) {
	writeUpdateJSON(w, status, map[string]any{"error": msg})
}
