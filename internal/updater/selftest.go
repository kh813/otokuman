package updater

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/repo"
	"otokuman/internal/web"
)

// RunSelfTest executes pre-activation validation for `otokuman selftest` (spec section 16.5 step 4):
// 1. OS/architecture check
// 2. Embedded static assets check
// 3. Config file syntax & validation check (if configPath exists)
// 4. Temporary SQLite migration & integrity verification
func RunSelfTest(ctx context.Context, configPath string) error {
	if runtime.GOOS == "" || runtime.GOARCH == "" {
		return fmt.Errorf("プラットフォーム情報の取得に失敗しました")
	}

	// 1. Verify embedded static assets
	if err := web.HasEmbeddedAssets(); err != nil {
		return fmt.Errorf("埋め込み静的ファイルの検証に失敗しました: %w", err)
	}

	// 2. Verify existing config.yaml if present
	if configPath != "" {
		if _, err := os.Stat(configPath); err == nil {
			if _, _, err := config.LoadOrInit(configPath); err != nil {
				return fmt.Errorf("設定ファイルの検証に失敗しました: %w", err)
			}
		}
	}

	// 3. Verify SQLite migrations & integrity on an isolated temporary DB
	tmpDir, err := os.MkdirTemp("", "otokuman-selftest-*")
	if err != nil {
		return fmt.Errorf("一時ディレクトリの作成に失敗しました: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	testDB, err := db.Open(filepath.Join(tmpDir, "selftest.db"))
	if err != nil {
		return fmt.Errorf("一時 DB のオープンに失敗しました: %w", err)
	}
	defer testDB.Close()

	if _, _, err := testDB.Migrate(ctx, "", clock.NewReal()); err != nil {
		return fmt.Errorf("一時 DB のマイグレーションに失敗しました: %w", err)
	}
	r := repo.New(testDB, clock.NewReal())
	if _, issues, err := r.VerifyIntegrity(ctx); err != nil || len(issues) > 0 {
		return fmt.Errorf("一時 DB の整合性検査に失敗しました: %v", err)
	}

	return nil
}
