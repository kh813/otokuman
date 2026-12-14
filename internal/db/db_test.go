package db

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"otokuman/internal/clock"
)

func TestBuildDSNWindowsDrivePath(t *testing.T) {
	dsn := buildDSN("C:/ProgramData/otokuman/app_data.db")
	if !strings.HasPrefix(dsn, "file:///C:/ProgramData/otokuman/app_data.db?") {
		t.Fatalf("Windows DSN has invalid URI authority: %q", dsn)
	}
	unixDSN := buildDSN("/var/lib/otokuman/app_data.db")
	if !strings.HasPrefix(unixDSN, "file:///var/lib/otokuman/app_data.db?") {
		t.Fatalf("Unix DSN unexpected: %q", unixDSN)
	}
}

func TestOpenPragmasAndMigrations(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "app_data.db")
	backupDir := filepath.Join(tmp, "backups")
	fc := clock.NewFixed(time.Date(2026, 12, 13, 12, 0, 0, 0, clock.JST()))

	d, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer d.Close()

	// Verify PRAGMAs
	var fk int
	if err := d.SQL().QueryRow("PRAGMA foreign_keys;").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = (%d, %v), want 1", fk, err)
	}
	var jm string
	if err := d.SQL().QueryRow("PRAGMA journal_mode;").Scan(&jm); err != nil || jm != "wal" {
		t.Fatalf("journal_mode = (%q, %v), want wal", jm, err)
	}

	// Migrate from empty DB
	embedded, err := LoadEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	applied, preBackup, err := d.Migrate(ctx, backupDir, fc)
	if err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	if applied != len(embedded) {
		t.Fatalf("applied = %d, want %d", applied, len(embedded))
	}
	if preBackup != "" {
		t.Fatalf("expected no pre-backup for fresh DB, got %q", preBackup)
	}

	// Verify initial 6 categories exist
	var catCount int
	if err := d.SQL().QueryRow("SELECT COUNT(*) FROM categories").Scan(&catCount); err != nil {
		t.Fatal(err)
	}
	if catCount != 6 {
		t.Fatalf("categories count = %d, want 6", catCount)
	}

	// Second migrate is a no-op
	applied2, _, err := d.Migrate(ctx, backupDir, fc)
	if err != nil || applied2 != 0 {
		t.Fatalf("second Migrate = (%d, %v), want (0, nil)", applied2, err)
	}

	// Verify upgrade from current latest -> next version creates pre-migration backup and keeps data intact
	migs, err := LoadEmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	nextVer := migs[len(migs)-1].Version + 1
	migs = append(migs, Migration{
		Version: nextVer,
		Name:    fmt.Sprintf("%04d_test_upgrade.sql", nextVer),
		SQL:     `CREATE TABLE test_upgrade_marker (id INTEGER PRIMARY KEY); INSERT INTO test_upgrade_marker VALUES (42);`,
	})
	appliedUp, preBk, err := d.MigrateWithList(ctx, migs, backupDir, fc)
	if err != nil {
		t.Fatalf("upgrade MigrateWithList failed: %v", err)
	}
	if appliedUp != 1 {
		t.Fatalf("appliedUp = %d, want 1", appliedUp)
	}
	if preBk == "" {
		t.Fatal("expected pre-migration backup path on schema upgrade")
	}
	if _, err := os.Stat(preBk); err != nil {
		t.Fatalf("pre-migration backup file missing: %v", err)
	}

	ver, err := d.UserVersion(ctx)
	if err != nil || ver != nextVer {
		t.Fatalf("user_version = (%d, %v), want %d", ver, err, nextVer)
	}
}

func TestForeignKeyAndCheckConstraints(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	d, err := Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, _, err := d.Migrate(ctx, "", nil); err != nil {
		t.Fatal(err)
	}

	// Foreign key violation: non-existent category_id
	_, err = d.SQL().Exec(`
		INSERT INTO vouchers (issuer, title, category_id, kind, initial_amount, remaining_amount, unit, created_at, updated_at)
		VALUES ('A', 'B', 99999, 'amount', 1000, 1000, '円', '2026-12-13T00:00:00+09:00', '2026-12-13T00:00:00+09:00')
	`)
	if err == nil {
		t.Fatal("expected FK violation for nonexistent category_id")
	}

	// CHECK violation: invalid kind
	_, err = d.SQL().Exec(`
		INSERT INTO vouchers (issuer, title, kind, initial_amount, remaining_amount, unit, created_at, updated_at)
		VALUES ('A', 'B', 'invalid_kind', 1000, 1000, '円', '2026-12-13T00:00:00+09:00', '2026-12-13T00:00:00+09:00')
	`)
	if err == nil {
		t.Fatal("expected CHECK violation for invalid kind")
	}

	// CHECK violation: positive delta on entry_type='use'
	res, err := d.SQL().Exec(`
		INSERT INTO vouchers (issuer, title, kind, initial_amount, remaining_amount, unit, created_at, updated_at)
		VALUES ('A', 'B', 'points', 1000, 1000, 'pt', '2026-12-13T00:00:00+09:00', '2026-12-13T00:00:00+09:00')
	`)
	if err != nil {
		t.Fatal(err)
	}
	vid, _ := res.LastInsertId()
	_, err = d.SQL().Exec(`
		INSERT INTO usage_logs (voucher_id, entry_type, delta, used_at, created_at)
		VALUES (?, 'use', 100, '2026-12-13T00:00:00+09:00', '2026-12-13T00:00:00+09:00')
	`, vid)
	if err == nil {
		t.Fatal("expected CHECK violation for positive delta with entry_type=use")
	}
}
