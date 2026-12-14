package updater

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Fixed IPC command types — updater NEVER executes arbitrary commands (spec section 16.5).
const (
	IPCActionApply = "apply_plan"
	IPCActionPing  = "ping"
)

type IPCRequest struct {
	Action   string `json:"action"`
	PlanPath string `json:"plan_path,omitempty"`
}

type IPCResponse struct {
	OK      bool   `json:"ok"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// UpdatePlan is written by webapp (or auto-apply scheduler) into DATA_DIR/update/plan.json
// and independently re-verified by the updater service before stopping webapp.
type UpdatePlan struct {
	TargetVersion string `json:"target_version"`
	FromVersion   string `json:"from_version"`
	AssetName     string `json:"asset_name"`
	ZipPath       string `json:"zip_path"`
	ChecksumsPath string `json:"checksums_path"`
	SigPath       string `json:"sig_path"`
	BackupDir     string `json:"backup_dir"`
	CreatedAt     string `json:"created_at"`
	Trigger       string `json:"trigger"` // "manual_ui" | "manual_cli" | "auto_nightly"
}

// UpdateState is persisted at DATA_DIR/update_state.json.
type UpdateState struct {
	Status          string `json:"status"` // "idle" | "verifying" | "committed" | "rolled_back" | "failed" | "deferred"
	Maintenance     bool   `json:"maintenance"`
	CurrentVersion  string `json:"current_version,omitempty"`
	TargetVersion   string `json:"target_version,omitempty"`
	LastCheckAt     string `json:"last_check_at,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	LastApplyAt     string `json:"last_apply_at,omitempty"`
	LastAutoRunDate string `json:"last_auto_run_date,omitempty"`
	LastResult      string `json:"last_result,omitempty"`
}

func LoadState(path string) UpdateState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return UpdateState{Status: "idle"}
	}
	var st UpdateState
	if err := json.Unmarshal(raw, &st); err != nil {
		return UpdateState{Status: "idle"}
	}
	return st
}

func SaveState(path string, st UpdateState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func SavePlan(path string, plan UpdatePlan) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func LoadPlan(path string) (*UpdatePlan, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p UpdatePlan
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// SendIPC sends a fixed IPCRequest to the updater service and waits for IPCResponse.
func SendIPC(ctx context.Context, addr string, req IPCRequest) (*IPCResponse, error) {
	conn, err := dialIPC(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("updater サービスへの接続に失敗しました: %w", err)
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}

	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}

	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("updater からの応答読み込みに失敗しました: %w", err)
	}
	var resp IPCResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("updater 応答の解析に失敗しました: %w", err)
	}
	return &resp, nil
}

// ServeIPCListener serves fixed IPC messages on an already opened net.Listener.
func ServeIPCListener(ctx context.Context, ln net.Listener, handler func(context.Context, IPCRequest) IPCResponse) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func(c net.Conn) {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(5 * time.Minute))
			br := bufio.NewReader(c)
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req IPCRequest
			var resp IPCResponse
			if err := json.Unmarshal(line, &req); err != nil {
				resp = IPCResponse{OK: false, Error: "IPC メッセージの形式が不正です"}
			} else {
				resp = handler(ctx, req)
			}
			out, _ := json.Marshal(resp)
			_, _ = c.Write(append(out, '\n'))
		}(conn)
	}
}

// ExtractWebappBinaryFromZip safely extracts ONLY the webapp binary from zipPath into destDir.
// Protects against ZipSlip traversal, corrupted ZIPs, and oversized entries.
// Updater NEVER replaces itself (spec 16.7).
func ExtractWebappBinaryFromZip(zipPath, destDir, goos string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("ZIP ファイルが破損しています: %w", err)
	}
	defer zr.Close()

	wantName := "otokuman"
	if goos == "windows" {
		wantName = "otokuman.exe"
	}

	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}

	const maxBinarySize = 200 * 1024 * 1024 // 200MB
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleaned := filepath.Clean(f.Name)
		if strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) {
			return "", fmt.Errorf("ZIP に不正なパスが含まれています: %q", f.Name)
		}
		base := filepath.Base(cleaned)
		if !strings.EqualFold(base, wantName) {
			continue
		}

		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("ZIP 内エントリの展開に失敗しました: %w", err)
		}
		outPath := filepath.Join(destDir, wantName)
		mode := os.FileMode(0o755)
		if runtime.GOOS == "windows" {
			mode = 0o700
		}
		outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return "", err
		}
		n, copyErr := io.Copy(outFile, io.LimitReader(rc, maxBinarySize+1))
		_ = rc.Close()
		closeErr := outFile.Close()
		if copyErr != nil {
			_ = os.Remove(outPath)
			return "", fmt.Errorf("ZIP 展開中にエラーが発生しました: %w", copyErr)
		}
		if closeErr != nil {
			_ = os.Remove(outPath)
			return "", closeErr
		}
		if n == 0 || n > maxBinarySize {
			_ = os.Remove(outPath)
			return "", fmt.Errorf("展開されたバイナリのサイズが不正です (%d バイト)", n)
		}
		return outPath, nil
	}

	return "", fmt.Errorf("ZIP に実行ファイル (%s) が含まれていません", wantName)
}

// ControlScriptName returns the platform control script filename inside INSTALL_DIR.
func ControlScriptName(goos string) string {
	if goos == "windows" {
		return "otokuman-ctl.ps1"
	}
	return "otokuman-ctl.sh"
}

// ExtractControlScriptFromZip safely extracts otokuman-ctl.ps1 (Windows) or otokuman-ctl.sh
// (macOS/Linux) from a verified release ZIP so CLI and Web UI updates keep binary & script in sync.
// Returns ("", false, nil) if the archive does not contain the control script.
func ExtractControlScriptFromZip(zipPath, destDir, goos string) (string, bool, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", false, fmt.Errorf("ZIP ファイルが破損しています: %w", err)
	}
	defer zr.Close()

	wantName := ControlScriptName(goos)
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", false, err
	}

	const maxScriptSize = 5 * 1024 * 1024 // 5MB
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleaned := filepath.Clean(f.Name)
		if strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) {
			return "", false, fmt.Errorf("ZIP に不正なパスが含まれています: %q", f.Name)
		}
		base := filepath.Base(cleaned)
		if !strings.EqualFold(base, wantName) {
			continue
		}

		rc, err := f.Open()
		if err != nil {
			return "", false, fmt.Errorf("ZIP 内スクリプトの展開に失敗しました: %w", err)
		}
		outPath := filepath.Join(destDir, wantName)
		mode := os.FileMode(0o755)
		if goos == "windows" {
			mode = 0o644
		}
		outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return "", false, err
		}
		n, copyErr := io.Copy(outFile, io.LimitReader(rc, maxScriptSize+1))
		_ = rc.Close()
		closeErr := outFile.Close()
		if copyErr != nil {
			_ = os.Remove(outPath)
			return "", false, fmt.Errorf("スクリプト展開中にエラーが発生しました: %w", copyErr)
		}
		if closeErr != nil {
			_ = os.Remove(outPath)
			return "", false, closeErr
		}
		if n == 0 || n > maxScriptSize {
			_ = os.Remove(outPath)
			return "", false, fmt.Errorf("展開されたスクリプトのサイズが不正です (%d バイト)", n)
		}
		return outPath, true, nil
	}

	return "", false, nil
}

// ExtractTrayBinaryFromZip safely extracts otokuman-tray.exe from a verified Windows release ZIP.
// Returns ("", false, nil) on non-Windows or if the archive does not contain otokuman-tray.exe.
func ExtractTrayBinaryFromZip(zipPath, destDir, goos string) (string, bool, error) {
	if goos != "windows" {
		return "", false, nil
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", false, fmt.Errorf("ZIP ファイルが破損しています: %w", err)
	}
	defer zr.Close()

	const wantName = "otokuman-tray.exe"
	const maxTraySize = 50 * 1024 * 1024 // 50MB
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", false, err
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleaned := filepath.Clean(f.Name)
		if strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) {
			return "", false, fmt.Errorf("ZIP に不正なパスが含まれています: %q", f.Name)
		}
		if !strings.EqualFold(filepath.Base(cleaned), wantName) {
			continue
		}

		rc, err := f.Open()
		if err != nil {
			return "", false, fmt.Errorf("ZIP 内トレイバイナリの展開に失敗しました: %w", err)
		}
		outPath := filepath.Join(destDir, wantName)
		outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			_ = rc.Close()
			return "", false, err
		}
		n, copyErr := io.Copy(outFile, io.LimitReader(rc, maxTraySize+1))
		_ = rc.Close()
		closeErr := outFile.Close()
		if copyErr != nil {
			_ = os.Remove(outPath)
			return "", false, fmt.Errorf("トレイバイナリ展開中にエラーが発生しました: %w", copyErr)
		}
		if closeErr != nil {
			_ = os.Remove(outPath)
			return "", false, closeErr
		}
		if n == 0 || n > maxTraySize {
			_ = os.Remove(outPath)
			return "", false, fmt.Errorf("展開されたトレイバイナリのサイズが不正です (%d バイト)", n)
		}
		return outPath, true, nil
	}

	return "", false, nil
}
