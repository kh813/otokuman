package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"otokuman/internal/api"
	"otokuman/internal/auth"
	"otokuman/internal/backup"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/domain"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

type fakeServiceController struct {
	mu          sync.Mutex
	stopped     bool
	stopCount   int
	startCount  int
	failStart   bool
	onStartHook func()
}

func (f *fakeServiceController) Stop(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	f.stopCount++
	return nil
}

func (f *fakeServiceController) Start(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCount++
	if f.onStartHook != nil {
		f.onStartHook()
	}
	if f.failStart {
		return errors.New("simulated binary crash on start")
	}
	f.stopped = false
	return nil
}

type fakeReleaseServer struct {
	srv            *httptest.Server
	pubKeyB64      string
	privKey        ed25519.PrivateKey
	mu             sync.Mutex
	tag            string
	prerelease     bool
	zipBytes       []byte
	checksumsBytes []byte
	sigBytes       []byte
	assetName      string
	redirectToEvil bool
	truncateZip    bool
	delayDownload  time.Duration
}

func newFakeReleaseServer(t *testing.T, tag string, binaryPayload []byte, goos, goarch string) *fakeReleaseServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	assetName, err := ExpectedAssetName(goos, goarch)
	if err != nil {
		t.Fatal(err)
	}

	frs := &fakeReleaseServer{
		pubKeyB64: base64.StdEncoding.EncodeToString(pub),
		privKey:   priv,
		tag:       tag,
		assetName: assetName,
	}
	frs.setValidArtifact(t, goos, binaryPayload)

	frs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		frs.mu.Lock()
		tag := frs.tag
		pre := frs.prerelease
		asset := frs.assetName
		zipB := append([]byte(nil), frs.zipBytes...)
		chkB := append([]byte(nil), frs.checksumsBytes...)
		sigB := append([]byte(nil), frs.sigBytes...)
		redir := frs.redirectToEvil
		trunc := frs.truncateZip
		delay := frs.delayDownload
		frs.mu.Unlock()

		base := frs.srv.URL
		relObj := GitHubRelease{
			TagName:    tag,
			Prerelease: pre,
			Assets: []ReleaseAsset{
				{Name: asset, BrowserDownloadURL: base + "/download/" + asset, Size: int64(len(zipB))},
				{Name: "checksums.txt", BrowserDownloadURL: base + "/download/checksums.txt", Size: int64(len(chkB))},
				{Name: "checksums.txt.sig", BrowserDownloadURL: base + "/download/checksums.txt.sig", Size: int64(len(sigB))},
			},
		}

		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			_ = json.NewEncoder(w).Encode(relObj)
		case strings.Contains(r.URL.Path, "/releases"):
			_ = json.NewEncoder(w).Encode([]GitHubRelease{relObj})
		case r.URL.Path == "/download/"+asset:
			if delay > 0 {
				time.Sleep(delay)
			}
			if redir {
				http.Redirect(w, r, "https://evil.example.com/malware.zip", http.StatusFound)
				return
			}
			if trunc {
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(zipB)+500))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(zipB[:len(zipB)/2])
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(zipB)
		case r.URL.Path == "/download/checksums.txt":
			_, _ = w.Write(chkB)
		case r.URL.Path == "/download/checksums.txt.sig":
			_, _ = w.Write(sigB)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(frs.srv.Close)
	return frs
}

func (f *fakeReleaseServer) setValidArtifact(t *testing.T, goos string, binPayload []byte) {
	t.Helper()
	binName := "otokuman"
	if goos == "windows" {
		binName = "otokuman.exe"
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(binName)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(binPayload)
	_ = zw.Close()

	zipB := buf.Bytes()
	sum := sha256.Sum256(zipB)
	chk := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), f.assetName))
	sig := SignChecksums(chk, f.privKey)

	f.mu.Lock()
	f.zipBytes = zipB
	f.checksumsBytes = chk
	f.sigBytes = sig
	f.mu.Unlock()
}

func setupUpdateEnv(t *testing.T) (paths.Layout, *config.Config, *db.DB, *repo.Repository, *backup.Manager, *clock.FixedClock) {
	t.Helper()
	tmp := t.TempDir()
	layout := paths.Layout{
		InstallDir: filepath.Join(tmp, "install"),
		DataDir:    filepath.Join(tmp, "data"),
	}
	if err := os.MkdirAll(layout.InstallDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.Mode = "none"
	cfg.Update.HealthTimeoutSec = 2

	fc := clock.NewFixed(time.Date(2026, 12, 13, 3, 35, 0, 0, clock.JST()))
	database, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, _, err := database.Migrate(context.Background(), "", fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	// Seed a voucher + image to verify preservation across updates & rollbacks
	v, err := repository.CreateVoucher(context.Background(), repo.CreateVoucherInput{
		Issuer: "保持確認社", Title: "優待券", Kind: domain.KindAmount, InitialAmount: 5000, Unit: "円",
	})
	if err != nil {
		t.Fatal(err)
	}
	imgData := []byte("voucher-photo-bytes")
	imgSum := sha256.Sum256(imgData)
	imgPath := filepath.Join(layout.ImagesDir(), "keep.jpg")
	_ = os.WriteFile(imgPath, imgData, 0o600)
	_, _ = repository.InsertImage(context.Background(), domain.VoucherImage{
		VoucherID: &v.ID, Path: "uploads/images/keep.jpg", Role: domain.RoleFront, SHA256: hex.EncodeToString(imgSum[:]),
	})

	// Write "old" webapp binary v0.3.0
	_ = os.WriteFile(layout.WebappBinary(), []byte("OLD-BINARY-V0.3.0"), 0o755)

	bkMgr := backup.NewManager(layout, cfg, database, repository, fc, nil)
	return layout, cfg, database, repository, bkMgr, fc
}

func TestSelfTestCommand(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.yaml")
	if _, _, err := config.LoadOrInit(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := RunSelfTest(context.Background(), cfgPath); err != nil {
		t.Fatalf("RunSelfTest failed: %v", err)
	}
}

func TestUpdateSuccessAndDataPreservationViaIPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	layout, cfg, _, repository, bkMgr, fc := setupUpdateEnv(t)
	frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW-BINARY-V0.3.1"), runtime.GOOS, runtime.GOARCH)
	client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))

	svcCtrl := &fakeServiceController{}
	ipcAddr := DefaultIPCAddr(layout.DataDir)
	var notifiedMsg string

	daemon := NewDaemon(layout, cfg, svcCtrl, client, fc, nil,
		WithDaemonPublicKey(frs.pubKeyB64),
		WithDaemonCurrentVer("v0.3.0"),
		WithDaemonIPCAddr(ipcAddr),
		WithDaemonHealthChecker(func(context.Context) error { return nil }),
		WithDaemonHealthPollInterval(10*time.Millisecond),
		WithDaemonNotifier(func(_ context.Context, text string) { notifiedMsg = text }),
	)

	// Start independent updater IPC daemon
	go func() { _ = daemon.Serve(ctx) }()
	time.Sleep(50 * time.Millisecond)

	mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil,
		WithCurrentVersion("v0.3.0"),
		WithPublicKey(frs.pubKeyB64),
		WithIPCAddr(ipcAddr),
		WithSelfTester(func(context.Context, string, string) error { return nil }),
	)

	plan, resp, err := mgr.PrepareAndApply(ctx, "manual_ui")
	if err != nil || !resp.OK || plan.TargetVersion != "v0.3.1" {
		t.Fatalf("PrepareAndApply failed: plan=%+v resp=%+v err=%v", plan, resp, err)
	}

	// Verify binary replaced with NEW version
	binData, _ := os.ReadFile(layout.WebappBinary())
	if string(binData) != "NEW-BINARY-V0.3.1" {
		t.Fatalf("binary content = %q, want NEW-BINARY-V0.3.1", string(binData))
	}

	// Verify DB, config, and image preserved
	v, err := repository.GetVoucher(ctx, 1)
	if err != nil || v.Issuer != "保持確認社" {
		t.Fatalf("voucher lost after update: %+v err=%v", v, err)
	}
	if _, err := os.Stat(layout.ConfigFile()); err != nil {
		t.Fatalf("config missing after update: %v", err)
	}
	if _, err := os.Stat(filepath.Join(layout.ImagesDir(), "keep.jpg")); err != nil {
		t.Fatalf("image missing after update: %v", err)
	}
	if !strings.Contains(notifiedMsg, "v0.3.1") {
		t.Fatalf("expected update webhook notification, got %q", notifiedMsg)
	}
}

func TestUpdateSecurityRejections(t *testing.T) {
	ctx := context.Background()

	t.Run("checksum mismatch", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
		// Tamper checksums and re-sign -> signature valid but ZIP SHA-256 wrong!
		frs.mu.Lock()
		frs.checksumsBytes = []byte(strings.Repeat("a", 64) + "  " + frs.assetName + "\n")
		frs.sigBytes = SignChecksums(frs.checksumsBytes, frs.privKey)
		frs.mu.Unlock()

		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil || !strings.Contains(err.Error(), "チェックサム") {
			t.Fatalf("expected checksum mismatch error, got %v", err)
		}
		binData, _ := os.ReadFile(layout.WebappBinary())
		if string(binData) != "OLD-BINARY-V0.3.0" {
			t.Fatalf("running binary modified on failure: %q", string(binData))
		}
	})

	t.Run("invalid signature", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
		frs.mu.Lock()
		frs.sigBytes = []byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + "\n")
		frs.mu.Unlock()

		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil || !strings.Contains(err.Error(), "署名") {
			t.Fatalf("expected signature error, got %v", err)
		}
	})

	t.Run("corrupted ZIP", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
		badZip := []byte("NOT-A-VALID-ZIP-FILE")
		sum := sha256.Sum256(badZip)
		chk := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), frs.assetName))
		frs.mu.Lock()
		frs.zipBytes = badZip
		frs.checksumsBytes = chk
		frs.sigBytes = SignChecksums(chk, frs.privKey)
		frs.mu.Unlock()

		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil || !strings.Contains(err.Error(), "ZIP") {
			t.Fatalf("expected corrupted ZIP error, got %v", err)
		}
	})

	t.Run("download interrupted / truncated", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW-LONG-BINARY-PAYLOAD-FOR-TRUNCATION"), runtime.GOOS, runtime.GOARCH)
		frs.mu.Lock()
		frs.truncateZip = true
		frs.mu.Unlock()

		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil {
			t.Fatal("expected error for truncated download")
		}
	})

	t.Run("download timeout", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
		frs.mu.Lock()
		frs.delayDownload = 300 * time.Millisecond
		frs.mu.Unlock()

		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"), WithDownloadTimeout(50*time.Millisecond))
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil {
			t.Fatal("expected timeout error")
		}
	})

	t.Run("redirect to unauthorized host blocked", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
		frs.mu.Lock()
		frs.redirectToEvil = true
		frs.mu.Unlock()

		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil || !strings.Contains(err.Error(), "リダイレクト") {
			t.Fatalf("expected unauthorized redirect error, got %v", err)
		}
	})

	t.Run("selftest failure aborts before IPC", func(t *testing.T) {
		layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
		frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
		client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
		ipcCalled := false
		mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil,
			WithCurrentVersion("v0.3.0"),
			WithPublicKey(frs.pubKeyB64),
			WithSelfTester(func(context.Context, string, string) error { return errors.New("selftest failed") }),
			WithIPCRequester(func(context.Context, string, IPCRequest) (*IPCResponse, error) {
				ipcCalled = true
				return &IPCResponse{OK: true}, nil
			}),
		)
		if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil || ipcCalled {
			t.Fatalf("expected selftest abort without IPC call: ipcCalled=%v err=%v", ipcCalled, err)
		}
	})

	t.Run("same, older, and prerelease versions ignored on stable", func(t *testing.T) {
		for _, tc := range []struct {
			tag string
			pre bool
		}{
			{"v0.3.0", false},
			{"v0.2.9", false},
			{"v0.4.0-rc1", true},
		} {
			layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
			frs := newFakeReleaseServer(t, tc.tag, []byte("NEW"), runtime.GOOS, runtime.GOARCH)
			frs.mu.Lock()
			frs.prerelease = tc.pre
			frs.mu.Unlock()

			client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
			mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil, WithCurrentVersion("v0.3.0"), WithPublicKey(frs.pubKeyB64))
			if _, _, err := mgr.PrepareAndApply(ctx, "manual_cli"); err == nil {
				t.Errorf("tag %s (pre=%v) should NOT be eligible on stable channel", tc.tag, tc.pre)
			}
		}
	})
}

func TestAutoRollbackRestoresOldBinaryAndPreUpdateDB(t *testing.T) {
	ctx := context.Background()
	layout, cfg, database, repository, bkMgr, fc := setupUpdateEnv(t)
	cfg.Update.HealthTimeoutSec = 1

	frs := newFakeReleaseServer(t, "v0.3.1", []byte("BROKEN-NEW-BINARY"), runtime.GOOS, runtime.GOARCH)
	client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))

	// Create pre-update backup
	bkRes, err := bkMgr.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate broken new version mutating DB before failing healthz
	svcCtrl := &fakeServiceController{
		onStartHook: func() {
			// On 1st start (new broken binary), corrupt DB by deleting voucher 1
			// Close DB handle first only during rollback test via direct update
		},
	}

	stageDir := filepath.Join(layout.UpdateDir(), "stage-rb")
	_ = os.MkdirAll(stageDir, 0o700)
	zipPath := filepath.Join(stageDir, frs.assetName)
	chkPath := filepath.Join(stageDir, "checksums.txt")
	sigPath := filepath.Join(stageDir, "checksums.txt.sig")
	_ = os.WriteFile(zipPath, frs.zipBytes, 0o600)
	_ = os.WriteFile(chkPath, frs.checksumsBytes, 0o600)
	_ = os.WriteFile(sigPath, frs.sigBytes, 0o600)

	// Mutate DB AFTER backup to prove rollback restores pre-update DB state!
	if _, _, err := repository.RecordUsage(ctx, 1, repo.RecordUsageInput{EntryType: domain.EntryUse, Amount: 4999}); err != nil {
		t.Fatal(err)
	}
	_ = database.Close() // Simulate webapp stopped during updater swap

	planPath := filepath.Join(layout.UpdateDir(), "plan-rb.json")
	_ = SavePlan(planPath, UpdatePlan{
		TargetVersion: "v0.3.1",
		FromVersion:   "v0.3.0",
		AssetName:     frs.assetName,
		ZipPath:       zipPath,
		ChecksumsPath: chkPath,
		SigPath:       sigPath,
		BackupDir:     bkRes.Dir,
		CreatedAt:     fc.NowRFC3339(),
		Trigger:       "manual_ui",
	})

	daemon := NewDaemon(layout, cfg, svcCtrl, client, fc, nil,
		WithDaemonPublicKey(frs.pubKeyB64),
		WithDaemonCurrentVer("v0.3.0"),
		WithDaemonHealthChecker(func(context.Context) error { return errors.New("healthz 503") }),
		WithDaemonHealthPollInterval(10*time.Millisecond),
		WithDaemonNotifier(func(context.Context, string) {}),
	)

	err = daemon.ExecutePlan(ctx, planPath)
	if err == nil || !strings.Contains(err.Error(), "ロールバック") {
		t.Fatalf("expected rollback error, got %v", err)
	}

	// Verify old binary was restored!
	binData, _ := os.ReadFile(layout.WebappBinary())
	if string(binData) != "OLD-BINARY-V0.3.0" {
		t.Fatalf("binary after rollback = %q, want OLD-BINARY-V0.3.0", string(binData))
	}

	// Verify DB was rolled back to pre-update state (remaining=5000, NOT 1)!
	reopenedDB, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedDB.Close()
	r2 := repo.New(reopenedDB, fc)
	v, err := r2.GetVoucher(ctx, 1)
	if err != nil || v.RemainingAmount != 5000 {
		t.Fatalf("expected pre-update DB restored with remaining=5000, got %+v err=%v", v, err)
	}

	st := LoadState(layout.UpdateStateFile())
	if st.Status != "rolled_back" || st.Maintenance {
		t.Fatalf("unexpected state after rollback: %+v", st)
	}
}

func TestDoubleExecutionAndMaintenance503(t *testing.T) {
	ctx := context.Background()
	layout, cfg, _, repository, bkMgr, fc := setupUpdateEnv(t)
	frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW"), runtime.GOOS, runtime.GOARCH)
	client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))

	blockCh := make(chan struct{})
	inApply := make(chan struct{})

	var srv *api.Server
	mgr := NewManager(layout, cfg, client, bkMgr, nil, fc, nil,
		WithCurrentVersion("v0.3.0"),
		WithPublicKey(frs.pubKeyB64),
		WithSelfTester(func(context.Context, string, string) error {
			close(inApply)
			<-blockCh
			return nil
		}),
		WithIPCRequester(func(context.Context, string, IPCRequest) (*IPCResponse, error) {
			return &IPCResponse{OK: true}, nil
		}),
	)
	srv = api.NewServer(cfg, repository, auth.NewVerifier(cfg.Auth), nil, api.WithUpdateHandler(mgr))
	mgr.maint = srv

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _, _ = mgr.PrepareAndApply(ctx, "manual_ui")
	}()

	<-inApply // Now inside active update & maintenance mode!

	// 1. Concurrent second PrepareAndApply must fail with ErrUpdateInProgress
	if _, _, err := mgr.PrepareAndApply(ctx, "manual_ui"); !errors.Is(err, ErrUpdateInProgress) {
		t.Fatalf("expected ErrUpdateInProgress, got %v", err)
	}

	// 2. Write API during update must return 503 Service Unavailable
	req := httptest.NewRequest(http.MethodPost, "/api/vouchers", strings.NewReader(`{"issuer":"X","title":"Y","kind":"amount","initial_amount":100,"unit":"円"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(api.HeaderRequestedWith, "otokuman")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/vouchers during update = %d, want 503", rec.Code)
	}

	close(blockCh)
	wg.Wait()
}

func TestNightlyAutoApplySchedulerRules(t *testing.T) {
	ctx := context.Background()
	layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)
	frs := newFakeReleaseServer(t, "v0.3.1", []byte("AUTO-NEW-V0.3.1"), runtime.GOOS, runtime.GOARCH)
	client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
	svcCtrl := &fakeServiceController{}

	var busy atomic.Bool
	var notifyCalled atomic.Int32

	makeDaemon := func() *Daemon {
		return NewDaemon(layout, cfg, svcCtrl, client, fc, nil,
			WithDaemonPublicKey(frs.pubKeyB64),
			WithDaemonCurrentVer("v0.3.0"),
			WithDaemonHealthChecker(func(context.Context) error { return nil }),
			WithDaemonHealthPollInterval(5*time.Millisecond),
			WithDaemonSelfTester(func(context.Context, string, string) error { return nil }),
			WithDaemonBusyChecker(func(context.Context) bool { return busy.Load() }, 80*time.Millisecond),
			WithDaemonNotifier(func(context.Context, string) { notifyCalled.Add(1) }),
		)
	}

	// 1. Disabled when auto_apply=false
	cfg.Update.AutoApply = false
	d := makeDaemon()
	if out, err := d.RunAutoApplyCheck(ctx); err != nil || out != "disabled" {
		t.Fatalf("auto_apply=false: got (%q, %v), want disabled", out, err)
	}
	cfg.Update.AutoApply = true

	// 2. Before apply_time (03:20 JST) -> not_due
	fc.Set(time.Date(2026, 12, 13, 3, 20, 0, 0, clock.JST()))
	if out, err := d.RunAutoApplyCheck(ctx); err != nil || out != "not_due" {
		t.Fatalf("03:20 JST: got (%q, %v), want not_due", out, err)
	}

	// 3. Past catch_up_hours (16:00 JST > 03:30+12h) -> not_due
	fc.Set(time.Date(2026, 12, 13, 16, 0, 0, 0, clock.JST()))
	if out, err := d.RunAutoApplyCheck(ctx); err != nil || out != "not_due" {
		t.Fatalf("16:00 JST: got (%q, %v), want not_due", out, err)
	}

	// 4. Within catch-up window (09:00 JST) WITHOUT today's 03:00 verified backup -> deferred_backup
	fc.Set(time.Date(2026, 12, 13, 9, 0, 0, 0, clock.JST()))
	if out, err := d.RunAutoApplyCheck(ctx); err != nil || out != "deferred_backup" {
		t.Fatalf("no backup: got (%q, %v), want deferred_backup", out, err)
	}

	// 5. Run today's 03:05 backup, but OCR is busy -> deferred_busy
	fc.Set(time.Date(2026, 12, 13, 3, 5, 0, 0, clock.JST()))
	if _, err := bkMgr.Run(ctx); err != nil {
		t.Fatal(err)
	}
	fc.Set(time.Date(2026, 12, 13, 9, 0, 0, 0, clock.JST()))
	busy.Store(true)
	if out, err := d.RunAutoApplyCheck(ctx); err != nil || out != "deferred_busy" {
		t.Fatalf("busy: got (%q, %v), want deferred_busy", out, err)
	}

	// 6. Idle + verified backup -> applies within catch-up window!
	busy.Store(false)
	out, err := d.RunAutoApplyCheck(ctx)
	if err != nil || out != "applied" {
		t.Fatalf("expected applied, got (%q, %v)", out, err)
	}
	binData, _ := os.ReadFile(layout.WebappBinary())
	if string(binData) != "AUTO-NEW-V0.3.1" {
		t.Fatalf("auto-apply binary = %q, want AUTO-NEW-V0.3.1", string(binData))
	}
	if notifyCalled.Load() == 0 {
		t.Fatal("expected webhook notification on auto-apply")
	}

	// 7. Calling again same day -> already_ran (no duplicate run!)
	if out2, err := d.RunAutoApplyCheck(ctx); err != nil || out2 != "already_ran" {
		t.Fatalf("second call same day: got (%q, %v), want already_ran", out2, err)
	}
}

func TestDaemonCommitSyncsControlScriptInInstallDir(t *testing.T) {
	ctx := context.Background()
	layout, cfg, _, _, bkMgr, fc := setupUpdateEnv(t)

	ctlName := ControlScriptName(runtime.GOOS)
	ctlPath := filepath.Join(layout.InstallDir, ctlName)
	if err := os.WriteFile(ctlPath, []byte("# old control script v0.3.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	frs := newFakeReleaseServer(t, "v0.3.1", []byte("NEW-BIN-V0.3.1"), runtime.GOOS, runtime.GOARCH)
	// Repack ZIP containing both the webapp binary and the updated control script
	binName := "otokuman"
	if runtime.GOOS == "windows" {
		binName = "otokuman.exe"
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	wBin, err := zw.Create(binName)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wBin.Write([]byte("NEW-BIN-V0.3.1"))
	wCtl, err := zw.Create(ctlName)
	if err != nil {
		t.Fatal(err)
	}
	wantCtl := "# updated control script v0.3.1\n"
	_, _ = wCtl.Write([]byte(wantCtl))
	_ = zw.Close()

	zipB := buf.Bytes()
	sum := sha256.Sum256(zipB)
	chk := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), frs.assetName))
	sig := SignChecksums(chk, frs.privKey)

	stageDir := filepath.Join(layout.UpdateDir(), "stage-ctl-sync")
	_ = os.MkdirAll(stageDir, 0o700)
	zipPath := filepath.Join(stageDir, frs.assetName)
	chkPath := filepath.Join(stageDir, "checksums.txt")
	sigPath := filepath.Join(stageDir, "checksums.txt.sig")
	_ = os.WriteFile(zipPath, zipB, 0o600)
	_ = os.WriteFile(chkPath, chk, 0o600)
	_ = os.WriteFile(sigPath, sig, 0o600)

	bkRes, err := bkMgr.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(layout.UpdateDir(), "plan-ctl-sync.json")
	_ = SavePlan(planPath, UpdatePlan{
		TargetVersion: "v0.3.1",
		FromVersion:   "v0.3.0",
		AssetName:     frs.assetName,
		ZipPath:       zipPath,
		ChecksumsPath: chkPath,
		SigPath:       sigPath,
		BackupDir:     bkRes.Dir,
		CreatedAt:     fc.NowRFC3339(),
		Trigger:       "manual_ui",
	})

	svcCtrl := &fakeServiceController{}
	client := NewReleaseClient(WithAPIBaseURLForTest(frs.srv.URL), WithRepoForTest("owner/otokuman"))
	daemon := NewDaemon(layout, cfg, svcCtrl, client, fc, nil,
		WithDaemonPublicKey(frs.pubKeyB64),
		WithDaemonCurrentVer("v0.3.0"),
		WithDaemonHealthChecker(func(context.Context) error { return nil }),
		WithDaemonHealthPollInterval(10*time.Millisecond),
		WithDaemonNotifier(func(context.Context, string) {}),
	)

	if err := daemon.ExecutePlan(ctx, planPath); err != nil {
		t.Fatalf("ExecutePlan failed: %v", err)
	}

	gotCtl, err := os.ReadFile(ctlPath)
	if err != nil {
		t.Fatalf("failed to read updated control script: %v", err)
	}
	if string(gotCtl) != wantCtl {
		t.Fatalf("control script = %q, want %q", string(gotCtl), wantCtl)
	}
}
