package check

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/domain"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

func TestCheckHealthyAndCorruptedBalance(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	layout := paths.Layout{
		InstallDir: filepath.Join(tmp, "install"),
		DataDir:    filepath.Join(tmp, "data"),
	}
	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	fc := clock.NewFixed(time.Date(2026, 12, 13, 12, 0, 0, 0, clock.JST()))

	// Healthy DB (even with Ollama offline -> OK overall, WARN for Ollama)
	rep := Run(ctx, layout, cfg, fc)
	var out bytes.Buffer
	rep.Print(&out)
	if !rep.OK {
		t.Fatalf("expected healthy check OK, got:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "残高整合性検算") {
		t.Fatalf("unexpected report output:\n%s", out.String())
	}

	// Introduce balance corruption -> check must fail (OK=false)
	database, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	r := repo.New(database, fc)
	v, err := r.CreateVoucher(ctx, repo.CreateVoucherInput{
		Issuer: "検算テスト社", Title: "券", Kind: domain.KindAmount, InitialAmount: 1000, Unit: "円",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.SQL().Exec(`UPDATE vouchers SET remaining_amount = 500 WHERE id = ?`, v.ID); err != nil {
		t.Fatal(err)
	}
	_ = database.Close()

	repBad := Run(ctx, layout, cfg, fc)
	if repBad.OK {
		t.Fatal("expected check to fail when voucher balance is inconsistent")
	}
}
