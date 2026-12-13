package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/domain"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

func TestBackupVerifyReplicatePruneAndRestore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	layout := paths.Layout{
		InstallDir: filepath.Join(tmp, "install"),
		DataDir:    filepath.Join(tmp, "data"),
	}
	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	copyToDir := filepath.Join(tmp, "nas_backup")

	fc := clock.NewFixed(time.Date(2026, 12, 13, 3, 0, 0, 0, clock.JST()))
	database, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, _, err := database.Migrate(ctx, layout.BackupsDir(), fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	// Create voucher, usage log, and committed image
	v, err := repository.CreateVoucher(ctx, repo.CreateVoucherInput{
		Issuer:        "バックアップ社",
		Title:         "優待ポイント",
		Kind:          domain.KindPoints,
		InitialAmount: 10000,
		Unit:          "pt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := repository.RecordUsage(ctx, v.ID, repo.RecordUsageInput{
		EntryType: domain.EntryUse,
		Amount:    4000,
		Note:      "利用1",
	}); err != nil {
		t.Fatal(err)
	}

	imgContent := []byte("synthetic-jpeg-content-for-backup-test")
	sum := sha256.Sum256(imgContent)
	imgSHA := hex.EncodeToString(sum[:])
	imgRel := "uploads/images/test-voucher.jpg"
	imgFull, _ := layout.SafeJoinData(imgRel)
	if err := os.WriteFile(imgFull, imgContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.InsertImage(ctx, domain.VoucherImage{
		VoucherID: &v.ID,
		Path:      imgRel,
		Role:      domain.RoleFront,
		SHA256:    imgSHA,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Backup.Keep = 2
	cfg.Backup.CopyTo = copyToDir

	mgr := NewManager(layout, cfg, database, repository, fc, nil)

	// Run 3 backups at different times -> keep=2 prunes the oldest
	var lastRes *Result
	for i := 0; i < 3; i++ {
		res, err := mgr.Run(ctx)
		if err != nil {
			t.Fatalf("backup %d failed: %v", i, err)
		}
		lastRes = res
		fc.Advance(24 * time.Hour)
	}

	entries, _ := os.ReadDir(layout.BackupsDir())
	if len(entries) != 2 {
		t.Fatalf("expected 2 kept backups, got %d", len(entries))
	}
	nasEntries, _ := os.ReadDir(copyToDir)
	if len(nasEntries) != 2 {
		t.Fatalf("expected 2 replicated backups in copy_to, got %d", len(nasEntries))
	}

	// LatestVerifiedSince finds the backup from today
	foundDir, mf, err := LatestVerifiedSince(ctx, layout.BackupsDir(), time.Date(2026, 12, 15, 0, 0, 0, 0, clock.JST()))
	if err != nil || foundDir == "" || mf == nil || !mf.Verified {
		t.Fatalf("LatestVerifiedSince failed: dir=%q mf=%+v err=%v", foundDir, mf, err)
	}

	// Restore to a completely separate directory and verify all vouchers, usage logs, and images match
	restoreDir := filepath.Join(tmp, "restored_data")
	if err := Restore(ctx, lastRes.Dir, restoreDir); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}

	restoredLayout := paths.Layout{DataDir: restoreDir}
	restoredDB, err := db.Open(restoredLayout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	restoredRepo := repo.New(restoredDB, fc)

	rv, err := restoredRepo.GetVoucher(ctx, v.ID)
	if err != nil || rv.RemainingAmount != 6000 || rv.Issuer != "バックアップ社" {
		t.Fatalf("restored voucher mismatch: %+v err=%v", rv, err)
	}
	rLogs, err := restoredRepo.ListUsageLogs(ctx, &v.ID, 10)
	if err != nil || len(rLogs) != 1 || rLogs[0].Delta != -4000 {
		t.Fatalf("restored usage logs mismatch: %+v err=%v", rLogs, err)
	}
	rImgBytes, err := os.ReadFile(filepath.Join(restoredLayout.ImagesDir(), "test-voucher.jpg"))
	if err != nil || string(rImgBytes) != string(imgContent) {
		t.Fatalf("restored image mismatch: err=%v", err)
	}

	// Tamper backup image -> VerifyBackupSet must detect mismatch
	if err := os.WriteFile(filepath.Join(lastRes.Dir, "images", "test-voucher.jpg"), []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBackupSet(ctx, lastRes.Dir); err == nil {
		t.Fatal("expected VerifyBackupSet to fail on tampered image")
	}
}
