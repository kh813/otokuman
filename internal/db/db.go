package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"otokuman/internal/clock"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type Migration struct {
	Version int
	Name    string
	SQL     string
}

// DB wraps a SQLite database handle with serialized writes and PRAGMA enforcement.
type DB struct {
	sqlDB   *sql.DB
	path    string
	writeMu sync.Mutex
}

// Open opens (or creates) the SQLite database with WAL, busy_timeout=5000, foreign_keys=ON, synchronous=NORMAL.
// It uses a single pooled connection so every query/transaction enforces foreign_keys=ON and avoids write lock contention.
func Open(dbPath string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("DB ディレクトリの作成に失敗しました: %w", err)
	}

	dsn := buildDSN(dbPath)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("SQLite のオープンに失敗しました: %w", err)
	}

	// Spec section 10: single writer connection + per-connection foreign_keys=ON.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := sqlDB.Exec(p); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("PRAGMA 設定に失敗しました (%s): %w", p, err)
		}
	}

	return &DB{
		sqlDB: sqlDB,
		path:  dbPath,
	}, nil
}

func toFileURIPath(dbPath string) string {
	// Convert to forward slashes and ensure a leading slash so Windows drive letters
	// (e.g. C:\ProgramData\...) become file:///C:/... instead of invalid authority file://C:/...
	slashed := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return slashed
}

func buildDSN(dbPath string) string {
	u := url.URL{
		Scheme: "file",
		Path:   toFileURIPath(dbPath),
	}
	q := u.Query()
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	u.RawQuery = q.Encode()
	return u.String()
}

// OpenReadOnly opens a standalone SQLite snapshot strictly read-only without modifying headers or creating WAL files.
func OpenReadOnly(dbPath string) (*DB, error) {
	u := url.URL{
		Scheme: "file",
		Path:   toFileURIPath(dbPath),
	}
	q := u.Query()
	q.Add("mode", "ro")
	q.Add("immutable", "1")
	u.RawQuery = q.Encode()

	sqlDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("読み取り専用 SQLite のオープンに失敗しました: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	return &DB{sqlDB: sqlDB, path: dbPath}, nil
}

func (d *DB) SQL() *sql.DB {
	return d.sqlDB
}

func (d *DB) Path() string {
	return d.path
}

func (d *DB) Close() error {
	if d.sqlDB == nil {
		return nil
	}
	return d.sqlDB.Close()
}

func (d *DB) Ping(ctx context.Context) error {
	var one int
	if err := d.sqlDB.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return err
	}
	return nil
}

// WithTx runs fn inside an exclusive serialized transaction.
func (d *DB) WithTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("トランザクション開始に失敗しました: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("トランザクションのコミットに失敗しました: %w", err)
	}
	return nil
}

// UserVersion returns PRAGMA user_version.
func (d *DB) UserVersion(ctx context.Context) (int, error) {
	var v int
	if err := d.sqlDB.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&v); err != nil {
		return 0, fmt.Errorf("user_version の取得に失敗しました: %w", err)
	}
	return v, nil
}

// SnapshotTo creates a consistent standalone SQLite snapshot using VACUUM INTO.
func (d *DB) SnapshotTo(ctx context.Context, destPath string) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return fmt.Errorf("スナップショット先ディレクトリの作成に失敗しました: %w", err)
	}
	// VACUUM INTO fails if target already exists.
	if err := os.Remove(destPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("既存スナップショットの削除に失敗しました: %w", err)
	}
	escaped := strings.ReplaceAll(destPath, "'", "''")
	if _, err := d.sqlDB.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s';", escaped)); err != nil {
		return fmt.Errorf("DB スナップショット (VACUUM INTO) に失敗しました: %w", err)
	}
	return nil
}

// LoadEmbeddedMigrations returns the built-in SQL migrations sorted by version.
func LoadEmbeddedMigrations() ([]Migration, error) {
	return loadMigrationsFromFS(migrationsFS, "migrations")
}

func loadMigrationsFromFS(fsys fs.FS, dir string) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("マイグレーション一覧の読み込みに失敗しました: %w", err)
	}
	var migs []Migration
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(ent.Name(), "_", 2)
		ver, err := strconv.Atoi(parts[0])
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("マイグレーションファイル名が不正です: %s", ent.Name())
		}
		content, err := fs.ReadFile(fsys, dir+"/"+ent.Name())
		if err != nil {
			return nil, err
		}
		migs = append(migs, Migration{
			Version: ver,
			Name:    ent.Name(),
			SQL:     string(content),
		})
	}
	sort.Slice(migs, func(i, j int) bool {
		return migs[i].Version < migs[j].Version
	})
	return migs, nil
}

// Migrate applies all pending embedded migrations. If existing data is present (user_version > 0)
// and backupDir is non-empty, a pre-migration snapshot is created before applying migrations.
func (d *DB) Migrate(ctx context.Context, backupDir string, clk clock.Clock) (applied int, preBackupPath string, err error) {
	migs, err := LoadEmbeddedMigrations()
	if err != nil {
		return 0, "", err
	}
	return d.MigrateWithList(ctx, migs, backupDir, clk)
}

// MigrateWithList applies pending migrations from a supplied list (useful for upgrade path tests).
func (d *DB) MigrateWithList(ctx context.Context, migs []Migration, backupDir string, clk clock.Clock) (applied int, preBackupPath string, err error) {
	if clk == nil {
		clk = clock.NewReal()
	}
	curVer, err := d.UserVersion(ctx)
	if err != nil {
		return 0, "", err
	}

	var pending []Migration
	for _, m := range migs {
		if m.Version > curVer {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return 0, "", nil
	}

	// Pre-migration automatic backup if DB already has schema (spec section 4 & 11.5).
	if curVer > 0 && backupDir != "" {
		ts := clk.Now().Format("20060102-150405")
		preBackupPath = filepath.Join(backupDir, fmt.Sprintf("pre-migrate-v%d-%s.db", curVer, ts))
		if err := d.SnapshotTo(ctx, preBackupPath); err != nil {
			return 0, "", fmt.Errorf("マイグレーション前バックアップに失敗しました: %w", err)
		}
	}

	for _, m := range pending {
		err := d.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
				return fmt.Errorf("マイグレーション %s (v%d) の適用に失敗しました: %w", m.Name, m.Version, err)
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", m.Version)); err != nil {
				return fmt.Errorf("user_version の更新に失敗しました (v%d): %w", m.Version, err)
			}
			return nil
		})
		if err != nil {
			return applied, preBackupPath, err
		}
		applied++
	}
	return applied, preBackupPath, nil
}
