package check

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"otokuman/internal/auth"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/ocr"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
	"otokuman/internal/tlsutil"
)

type Item struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "OK" | "WARN" | "NG"
	Detail string `json:"detail"`
}

type Report struct {
	OK    bool   `json:"ok"`
	Items []Item `json:"items"`
}

// Run executes the diagnostic suite for `otokuman check` (spec section 11.1).
func Run(ctx context.Context, layout paths.Layout, cfg *config.Config, clk clock.Clock) *Report {
	rep := &Report{OK: true}
	add := func(name, status, detail string) {
		rep.Items = append(rep.Items, Item{Name: name, Status: status, Detail: detail})
		if status == "NG" {
			rep.OK = false
		}
	}

	// 1. Config check
	if err := cfg.Validate(config.ValidateOptions{}); err != nil {
		add("設定ファイル", "NG", err.Error())
	} else {
		add("設定ファイル", "OK", layout.ConfigFile())
	}

	// 2. Directory write permissions check
	if err := layout.EnsureDataDirs(); err != nil {
		add("データディレクトリ権限", "NG", err.Error())
	} else {
		probe := filepath.Join(layout.LogsDir(), ".perm_probe")
		if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
			add("データディレクトリ権限", "NG", fmt.Sprintf("書き込み不可 (%s): %v", layout.DataDir, err))
		} else {
			_ = os.Remove(probe)
			add("データディレクトリ権限", "OK", layout.DataDir)
		}
	}

	// 3. DB & Balance Integrity Check
	database, err := db.Open(layout.DBFile())
	if err != nil {
		add("データベース接続", "NG", err.Error())
	} else {
		defer database.Close()
		if _, _, err := database.Migrate(ctx, layout.BackupsDir(), clk); err != nil {
			add("DB マイグレーション", "NG", err.Error())
		} else {
			ver, _ := database.UserVersion(ctx)
			add("データベース接続", "OK", fmt.Sprintf("スキーマ v%d (%s)", ver, layout.DBFile()))

			r := repo.New(database, clk)
			checked, issues, err := r.VerifyIntegrity(ctx)
			if err != nil {
				add("残高整合性検算", "NG", err.Error())
			} else if len(issues) > 0 {
				add("残高整合性検算", "NG", fmt.Sprintf("%d 件の不整合を検出（全 %d 件検査）", len(issues), checked))
			} else {
				add("残高整合性検算", "OK", fmt.Sprintf("全 %d 件の残高が一致しました", checked))
			}

			// Basic password lock status
			bl := auth.NewBasicLockManager(cfg.Auth, database, clk).Status()
			if bl.Enabled {
				add("パスワードロック", "OK", fmt.Sprintf("有効 (Basic 認証 / user=%s / source=%s)", bl.Username, bl.Source))
			} else {
				add("パスワードロック", "OK", "無効（設定画面または otokuman passwd で有効化できます）")
			}
		}
	}

	// 3b. SSL/TLS certificate check
	if !cfg.Server.TLS.Enabled {
		add("SSL/TLS", "OK", "無効（HTTP モード / 設定画面または config.yaml の server.tls.enabled で有効化可）")
	} else {
		info, err := tlsutil.Inspect(layout, cfg.Server.TLS)
		if err != nil {
			add("SSL/TLS 証明書", "NG", err.Error())
		} else if info.IsSelfSigned && !info.Exists {
			add("SSL/TLS 証明書", "OK", fmt.Sprintf("自己署名証明書を起動時に自動生成します (%s)", info.CertFile))
		} else if !info.IsSelfSigned && !info.Exists {
			add("SSL/TLS 証明書", "NG", fmt.Sprintf("カスタム証明書が見つかりません (%s / %s)", info.CertFile, info.KeyFile))
		} else {
			add("SSL/TLS 証明書", "OK", fmt.Sprintf("有効 (%s / %s / 期限 %s)", info.Mode, info.CertFile, info.NotAfter))
		}
	}

	// 4. Ollama / OCR check (optional dependency -> WARN if unavailable, not NG)
	prov, err := ocr.NewProvider(cfg.OCR, nil)
	if err != nil {
		add("OCR プロバイダ", "WARN", err.Error())
	} else {
		ready, detail := prov.CheckReady(ctx)
		if ready {
			add("OCR (Ollama)", "OK", detail)
		} else {
			add("OCR (Ollama)", "WARN", detail+"（手動入力は利用可能です）")
		}
	}

	// 5. Notification destinations check (env presence only, never print URLs)
	configuredDest := 0
	enabledDest := 0
	for _, d := range cfg.Notify.Destinations {
		if d.Enabled {
			enabledDest++
			if os.Getenv(d.Env) != "" {
				configuredDest++
			}
		}
	}
	if enabledDest == 0 {
		add("Webhook 通知先", "WARN", "有効な送信先がありません")
	} else if configuredDest == 0 {
		add("Webhook 通知先", "WARN", fmt.Sprintf("有効 %d 件中、環境変数が設定済みの送信先は 0 件です", enabledDest))
	} else {
		add("Webhook 通知先", "OK", fmt.Sprintf("有効 %d 件中 %d 件の環境変数が設定済み", enabledDest, configuredDest))
	}

	return rep
}

func (r *Report) Print(w io.Writer) {
	for _, it := range r.Items {
		fmt.Fprintf(w, "[%s] %s: %s\n", it.Status, it.Name, it.Detail)
	}
	if r.OK {
		fmt.Fprintln(w, "検査結果: 正常")
	} else {
		fmt.Fprintln(w, "検査結果: 問題が検出されました")
	}
}
