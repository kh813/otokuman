package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/logging"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

const BackupPrefix = "backup-"

type Manifest struct {
	CreatedAt    string            `json:"created_at"`
	DBFile       string            `json:"db_file"`
	DBSHA256     string            `json:"db_sha256"`
	ImageHashes  map[string]string `json:"image_hashes"` // filename -> sha256
	VoucherCount int               `json:"voucher_count"`
	Verified     bool              `json:"verified"`
}

type Result struct {
	Dir      string
	CopiedTo string
	Manifest Manifest
}

type Manager struct {
	layout paths.Layout
	cfg    *config.Config
	db     *db.DB
	repo   *repo.Repository
	clk    clock.Clock
	logger *logging.Logger

	mu      sync.Mutex
	lastDay string
}

func NewManager(layout paths.Layout, cfg *config.Config, database *db.DB, r *repo.Repository, clk clock.Clock, logger *logging.Logger) *Manager {
	if clk == nil {
		clk = clock.NewReal()
	}
	return &Manager{
		layout: layout,
		cfg:    cfg,
		db:     database,
		repo:   r,
		clk:    clk,
		logger: logger,
	}
}

// Run creates a consistent SQLite snapshot + matching committed image set, verifies hashes,
// optionally replicates to backup.copy_to, and prunes old generations beyond backup.keep.
func (m *Manager) Run(ctx context.Context) (*Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.clk.Now()
	setName := BackupPrefix + now.Format("20060102-150405")
	setDir := filepath.Join(m.layout.BackupsDir(), setName)
	// Ensure uniqueness if called twice within the same second (e.g. in tests)
	if _, err := os.Stat(setDir); err == nil {
		setName = fmt.Sprintf("%s-%03d", setName, now.Nanosecond()/1e6)
		setDir = filepath.Join(m.layout.BackupsDir(), setName)
	}

	if err := os.MkdirAll(filepath.Join(setDir, "images"), 0o700); err != nil {
		return nil, fmt.Errorf("バックアップディレクトリの作成に失敗しました: %w", err)
	}

	// 1. Consistent SQLite snapshot via VACUUM INTO (never copy live WAL/SHM directly)
	dbSnapPath := filepath.Join(setDir, "app_data.db")
	if err := m.db.SnapshotTo(ctx, dbSnapPath); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}
	dbHash, err := fileSHA256(dbSnapPath)
	if err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}

	// 2. Copy all committed images referenced by the snapshot and verify SHA-256
	snapDB, err := db.OpenReadOnly(dbSnapPath)
	if err != nil {
		_ = os.RemoveAll(setDir)
		return nil, fmt.Errorf("バックアップ DB の検証オープンに失敗しました: %w", err)
	}
	snapRepo := repo.New(snapDB, m.clk)
	vCount, issues, err := snapRepo.VerifyIntegrity(ctx)
	if err != nil || len(issues) > 0 {
		_ = snapDB.Close()
		_ = os.RemoveAll(setDir)
		return nil, fmt.Errorf("バックアップ DB の残高整合性検証に失敗しました (不整合 %d 件): %v", len(issues), err)
	}
	imgs, err := snapRepo.ListAllCommittedImages(ctx)
	_ = snapDB.Close()
	if err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}

	imageHashes := make(map[string]string, len(imgs))
	for _, img := range imgs {
		srcPath, err := m.layout.SafeJoinData(img.Path)
		if err != nil {
			_ = os.RemoveAll(setDir)
			return nil, fmt.Errorf("参照画像パスが不正です (%s): %w", img.Path, err)
		}
		base := filepath.Base(srcPath)
		dstPath := filepath.Join(setDir, "images", base)
		if err := copyFile(srcPath, dstPath); err != nil {
			_ = os.RemoveAll(setDir)
			return nil, fmt.Errorf("参照画像 (%s) のバックアップコピーに失敗しました: %w", base, err)
		}
		actualHash, err := fileSHA256(dstPath)
		if err != nil {
			_ = os.RemoveAll(setDir)
			return nil, err
		}
		if img.SHA256 != "" && actualHash != img.SHA256 {
			_ = os.RemoveAll(setDir)
			return nil, fmt.Errorf("参照画像 (%s) のハッシュが一致しません (expected=%s actual=%s)", base, img.SHA256, actualHash)
		}
		imageHashes[base] = actualHash
	}

	manifest := Manifest{
		CreatedAt:    now.Format(time.RFC3339),
		DBFile:       "app_data.db",
		DBSHA256:     dbHash,
		ImageHashes:  imageHashes,
		VoucherCount: vCount,
		Verified:     true,
	}
	if err := writeManifest(filepath.Join(setDir, "manifest.json"), manifest); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}

	// Verify the completed backup set
	if err := VerifyBackupSet(ctx, setDir); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, fmt.Errorf("バックアップセット検証に失敗しました: %w", err)
	}

	// 3. Replicate to copy_to if configured
	copiedTo := ""
	if targetRoot := strings.TrimSpace(m.cfg.Backup.CopyTo); targetRoot != "" {
		copiedTo = filepath.Join(targetRoot, setName)
		if err := copyDir(setDir, copiedTo); err != nil {
			return nil, fmt.Errorf("バックアップの外部複製 (%s) に失敗しました: %w", copiedTo, err)
		}
		if err := VerifyBackupSet(ctx, copiedTo); err != nil {
			return nil, fmt.Errorf("外部複製先バックアップの検証に失敗しました: %w", err)
		}
	}

	// 4. Prune old generations
	keep := m.cfg.Backup.Keep
	if keep <= 0 {
		keep = 14
	}
	_ = pruneOldBackups(m.layout.BackupsDir(), keep)
	if targetRoot := strings.TrimSpace(m.cfg.Backup.CopyTo); targetRoot != "" {
		_ = pruneOldBackups(targetRoot, keep)
	}

	if m.logger != nil {
		m.logger.Info("backup", "バックアップが完了しました", map[string]any{
			"dir":           setDir,
			"copied_to":     copiedTo,
			"voucher_count": vCount,
			"image_count":   len(imageHashes),
		})
	}

	return &Result{
		Dir:      setDir,
		CopiedTo: copiedTo,
		Manifest: manifest,
	}, nil
}

// StartScheduler runs a daily backup at cfg.Backup.Time (default 03:00 JST).
func (m *Manager) StartScheduler(ctx context.Context) {
	if !m.cfg.Backup.Enabled {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := m.clk.Now()
				today := now.Format("2006-01-02")
				if now.Format("15:04") >= m.cfg.Backup.Time {
					m.mu.Lock()
					already := m.lastDay == today
					m.mu.Unlock()
					if !already {
						if _, err := m.Run(ctx); err == nil {
							m.mu.Lock()
							m.lastDay = today
							m.mu.Unlock()
						}
					}
				}
			}
		}
	}()
}

// VerifyBackupSet validates DB hash, DB integrity, and every referenced image hash inside backupDir.
func VerifyBackupSet(ctx context.Context, backupDir string) error {
	raw, err := os.ReadFile(filepath.Join(backupDir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("manifest.json が読み込めません: %w", err)
	}
	var mf Manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return fmt.Errorf("manifest.json の解析に失敗しました: %w", err)
	}
	if !mf.Verified {
		return fmt.Errorf("未検証のバックアップセットです")
	}

	dbPath := filepath.Join(backupDir, mf.DBFile)
	actualDBHash, err := fileSHA256(dbPath)
	if err != nil {
		return fmt.Errorf("バックアップ DB が見つかりません: %w", err)
	}
	if actualDBHash != mf.DBSHA256 {
		return fmt.Errorf("バックアップ DB のハッシュが一致しません")
	}

	for name, expectedHash := range mf.ImageHashes {
		imgPath := filepath.Join(backupDir, "images", name)
		actualHash, err := fileSHA256(imgPath)
		if err != nil {
			return fmt.Errorf("バックアップ画像 (%s) が欠落しています: %w", name, err)
		}
		if actualHash != expectedHash {
			return fmt.Errorf("バックアップ画像 (%s) のハッシュが不一致です", name)
		}
	}

	// Open DB read-only and check integrity (never mutates backup file)
	snapDB, err := db.OpenReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer snapDB.Close()
	r := repo.New(snapDB, nil)
	_, issues, err := r.VerifyIntegrity(ctx)
	if err != nil {
		return err
	}
	if len(issues) > 0 {
		return fmt.Errorf("バックアップ DB に残高不整合 (%d 件) があります", len(issues))
	}
	return nil
}

// Restore restores a verified backup set into a target DATA_DIR (must be offline/stopped).
func Restore(ctx context.Context, backupDir, targetDataDir string) error {
	if err := VerifyBackupSet(ctx, backupDir); err != nil {
		return fmt.Errorf("復元元バックアップの検証に失敗しました: %w", err)
	}
	targetLayout := paths.Layout{DataDir: targetDataDir}
	if err := targetLayout.EnsureDataDirs(); err != nil {
		return err
	}

	// Remove stale WAL/SHM only because target DB service is stopped during restore
	_ = os.Remove(targetLayout.DBFile() + "-wal")
	_ = os.Remove(targetLayout.DBFile() + "-shm")

	// Use SQLite SnapshotTo from verified backup DB into target DB for clean restore
	srcDB, err := db.OpenReadOnly(filepath.Join(backupDir, "app_data.db"))
	if err != nil {
		return fmt.Errorf("復元元 DB を開けませんでした: %w", err)
	}
	if err := srcDB.SnapshotTo(ctx, targetLayout.DBFile()); err != nil {
		_ = srcDB.Close()
		return fmt.Errorf("DB の復元に失敗しました: %w", err)
	}
	_ = srcDB.Close()

	// Restore images
	imgDir := filepath.Join(backupDir, "images")
	entries, err := os.ReadDir(imgDir)
	if err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			src := filepath.Join(imgDir, ent.Name())
			dst := filepath.Join(targetLayout.ImagesDir(), ent.Name())
			if err := copyFile(src, dst); err != nil {
				return fmt.Errorf("画像 (%s) の復元に失敗しました: %w", ent.Name(), err)
			}
		}
	}
	return nil
}

// LatestVerifiedSince checks whether a verified backup set exists at or after since.
func LatestVerifiedSince(ctx context.Context, backupsDir string, since time.Time) (string, *Manifest, error) {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, nil
		}
		return "", nil, err
	}
	var names []string
	for _, ent := range entries {
		if ent.IsDir() && strings.HasPrefix(ent.Name(), BackupPrefix) {
			names = append(names, ent.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	for _, name := range names {
		dir := filepath.Join(backupsDir, name)
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			continue
		}
		var mf Manifest
		if err := json.Unmarshal(raw, &mf); err != nil {
			continue
		}
		ts, err := time.Parse(time.RFC3339, mf.CreatedAt)
		if err != nil || ts.Before(since) {
			continue
		}
		if err := VerifyBackupSet(ctx, dir); err != nil {
			continue
		}
		return dir, &mf, nil
	}
	return "", nil, nil
}

func pruneOldBackups(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var dirs []string
	for _, ent := range entries {
		if ent.IsDir() && strings.HasPrefix(ent.Name(), BackupPrefix) {
			dirs = append(dirs, ent.Name())
		}
	}
	sort.Strings(dirs) // oldest first
	if len(dirs) <= keep {
		return nil
	}
	for _, old := range dirs[:len(dirs)-keep] {
		_ = os.RemoveAll(filepath.Join(dir, old))
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return copyFile(path, target)
	})
}

func writeManifest(path string, mf Manifest) error {
	b, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}
