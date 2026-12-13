package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"otokuman/internal/config"
)

func getFreeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestE2ERealBinarySmokeAndRestartPreservation(t *testing.T) {
	tmp := t.TempDir()
	binName := "otokuman"
	if runtime.GOOS == "windows" {
		binName = "otokuman.exe"
	}
	binPath := filepath.Join(tmp, binName)

	// Build real binary with CGO_ENABLED=0 and ldflags
	buildCmd := exec.Command("go", "build",
		"-ldflags", "-X otokuman/internal/version.Version=v0.5.0-e2e -X otokuman/internal/version.Commit=abc1234",
		"-o", binPath, ".",
	)
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	dataDir := filepath.Join(tmp, "data")
	installDir := filepath.Join(tmp, "install")
	baseEnv := append(os.Environ(),
		"OTOKUMAN_DATA_DIR="+dataDir,
		"OTOKUMAN_INSTALL_DIR="+installDir,
	)

	// 1. version command
	verOut, err := exec.Command(binPath, "version").CombinedOutput()
	if err != nil || !strings.Contains(string(verOut), "v0.5.0-e2e") {
		t.Fatalf("version failed: %v %s", err, string(verOut))
	}

	// 2. selftest command
	stOut, err := exec.Command(binPath, "selftest").CombinedOutput()
	if err != nil || !strings.Contains(string(stOut), "OK") {
		t.Fatalf("selftest failed: %v %s", err, string(stOut))
	}

	// Prepare dev config with free port and auth.mode=none
	listenAddr := getFreeLoopbackAddr(t)
	cfg := config.Default()
	cfg.Server.Listen = listenAddr
	cfg.Auth.Mode = "none"
	cfg.Notify.Enabled = false
	cfg.Update.CheckEnabled = false
	if err := config.Save(filepath.Join(dataDir, "config.yaml"), cfg); err != nil {
		t.Fatal(err)
	}

	startServer := func() (*exec.Cmd, func()) {
		cmd := exec.Command(binPath, "serve", "--dev-no-auth")
		cmd.Env = baseEnv
		var logs bytes.Buffer
		cmd.Stderr = &logs
		if err := cmd.Start(); err != nil {
			t.Fatalf("failed to start server: %v", err)
		}

		// Wait for /healthz
		client := &http.Client{Timeout: 2 * time.Second}
		deadline := time.Now().Add(10 * time.Second)
		ready := false
		for time.Now().Before(deadline) {
			resp, err := client.Get("http://" + listenAddr + "/healthz")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !ready {
			_ = cmd.Process.Kill()
			t.Fatalf("server did not become healthy at %s; logs:\n%s", listenAddr, logs.String())
		}

		stop := func() {
			_ = cmd.Process.Signal(os.Interrupt)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		return cmd, stop
	}

	httpDo := func(method, path, body string) (int, []byte) {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, "http://"+listenAddr+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Requested-With", "otokuman")
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	// 3. First boot: run full API smoke flow
	_, stop1 := startServer()

	// Embedded UI loads
	code, html := httpDo(http.MethodGet, "/", "")
	if code != http.StatusOK || !strings.Contains(string(html), "otokuman") {
		stop1()
		t.Fatalf("GET / = %d", code)
	}

	// /readyz responds even when Ollama is offline
	code, readyBody := httpDo(http.MethodGet, "/readyz", "")
	if code != http.StatusOK || !strings.Contains(string(readyBody), `"db":true`) {
		stop1()
		t.Fatalf("GET /readyz = %d %s", code, string(readyBody))
	}

	// Create 10000pt voucher
	code, cBody := httpDo(http.MethodPost, "/api/vouchers",
		`{"issuer":"E2Eテスト社","title":"優待ポイント","kind":"points","initial_amount":10000,"unit":"pt","expires_at":"2027-03-31"}`)
	if code != http.StatusCreated {
		stop1()
		t.Fatalf("POST /api/vouchers = %d %s", code, string(cBody))
	}

	// Split usage: 3000 -> 5000 -> 2000
	for _, amt := range []int{3000, 5000, 2000} {
		code, uBody := httpDo(http.MethodPost, "/api/vouchers/1/usage", fmt.Sprintf(`{"entry_type":"use","amount":%d}`, amt))
		if code != http.StatusCreated {
			stop1()
			t.Fatalf("usage %d = %d %s", amt, code, string(uBody))
		}
	}

	// Verify balance 0 and status closed
	code, gBody := httpDo(http.MethodGet, "/api/vouchers/1", "")
	if code != http.StatusOK || !strings.Contains(string(gBody), `"remaining_amount":0`) || !strings.Contains(string(gBody), `"status":"closed"`) {
		stop1()
		t.Fatalf("GET /api/vouchers/1 = %d %s", code, string(gBody))
	}

	// Cancel first usage (+3000)
	code, canBody := httpDo(http.MethodPost, "/api/usage/1/cancel", `{"note":"E2E取消"}`)
	if code != http.StatusCreated || !strings.Contains(string(canBody), `"remaining_amount":3000`) {
		stop1()
		t.Fatalf("cancel = %d %s", code, string(canBody))
	}

	stop1()

	// 4. Run `otokuman check` CLI
	chkCmd := exec.Command(binPath, "check")
	chkCmd.Env = baseEnv
	chkOut, err := chkCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(chkOut), "検査結果: 正常") {
		t.Fatalf("check CLI failed: %v\n%s", err, string(chkOut))
	}

	// 5. Run `otokuman backup` CLI
	bkCmd := exec.Command(binPath, "backup")
	bkCmd.Env = baseEnv
	bkOut, err := bkCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(bkOut), "バックアップを作成・検証しました") {
		t.Fatalf("backup CLI failed: %v\n%s", err, string(bkOut))
	}

	// 6. Second boot: verify startup initialization does NOT overwrite existing DB or config!
	_, stop2 := startServer()
	defer stop2()

	code, gBody2 := httpDo(http.MethodGet, "/api/vouchers/1", "")
	if code != http.StatusOK {
		t.Fatalf("GET after restart = %d %s", code, string(gBody2))
	}
	var parsed struct {
		Voucher struct {
			Issuer          string `json:"issuer"`
			RemainingAmount int64  `json:"remaining_amount"`
		} `json:"voucher"`
	}
	_ = json.Unmarshal(gBody2, &parsed)
	if parsed.Voucher.Issuer != "E2Eテスト社" || parsed.Voucher.RemainingAmount != 3000 {
		t.Fatalf("data lost/modified across restart: %+v", parsed.Voucher)
	}
}
