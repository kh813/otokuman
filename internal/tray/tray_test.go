package tray

import (
	"bytes"
	"context"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestResolveLocalEndpoint(t *testing.T) {
	// Missing file falls back to default 8080
	port, url := ResolveLocalEndpoint(filepath.Join(t.TempDir(), "missing.yaml"))
	if port != "8080" || url != "http://127.0.0.1:8080" {
		t.Fatalf("missing config = (%q, %q), want (8080, http://127.0.0.1:8080)", port, url)
	}

	// Custom port in config.yaml
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("server:\n  listen: \"0.0.0.0:18080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	port, url = ResolveLocalEndpoint(cfgPath)
	if port != "18080" || url != "http://127.0.0.1:18080" {
		t.Fatalf("custom config = (%q, %q), want (18080, http://127.0.0.1:18080)", port, url)
	}

	// HTTPS enabled in config.yaml
	tlsCfgPath := filepath.Join(t.TempDir(), "tls_config.yaml")
	if err := os.WriteFile(tlsCfgPath, []byte("server:\n  listen: \"0.0.0.0:8443\"\n  tls:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	port, url = ResolveLocalEndpoint(tlsCfgPath)
	if port != "8443" || url != "https://127.0.0.1:8443" {
		t.Fatalf("tls config = (%q, %q), want (8443, https://127.0.0.1:8443)", port, url)
	}
}

func TestPollStatusStates(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","version":"v0.1.0"}`))
		})
		mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ready","ready":true,"ocr":{"ready":true}}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
		cfg := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(cfg, []byte("server:\n  listen: \"127.0.0.1:"+port+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		st := PollStatus(context.Background(), srv.Client(), cfg)
		if st.State != StateRunning {
			t.Fatalf("State = %v, want StateRunning (err=%s)", st.State, st.LastError)
		}
		if st.Version != "v0.1.0" {
			t.Fatalf("Version = %q, want v0.1.0", st.Version)
		}
		if !strings.Contains(st.Tooltip, "稼働中") {
			t.Fatalf("Tooltip = %q, want to contain 稼働中", st.Tooltip)
		}
	})

	t.Run("degraded", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"status":"ok","version":"v0.1.0"}`))
		})
		mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"degraded","ready":false,"ocr":{"ready":false}}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
		cfg := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(cfg, []byte("server:\n  listen: \"127.0.0.1:"+port+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		st := PollStatus(context.Background(), srv.Client(), cfg)
		if st.State != StateDegraded {
			t.Fatalf("State = %v, want StateDegraded", st.State)
		}
		if !strings.Contains(st.Header, "一部機能低下") {
			t.Fatalf("Header = %q, want 一部機能低下", st.Header)
		}
	})

	t.Run("stopped", func(t *testing.T) {
		cfg := filepath.Join(t.TempDir(), "config.yaml")
		// Bind an ephemeral port and immediately close it so connection is refused
		srv := httptest.NewServer(http.NewServeMux())
		port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
		srv.Close()
		if err := os.WriteFile(cfg, []byte("server:\n  listen: \"127.0.0.1:"+port+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		st := PollStatus(context.Background(), nil, cfg)
		if st.State != StateStopped {
			t.Fatalf("State = %v, want StateStopped", st.State)
		}
		if !strings.Contains(st.Header, "停止中") {
			t.Fatalf("Header = %q, want 停止中", st.Header)
		}
	})
}

func TestTruncateUTF16(t *testing.T) {
	long := strings.Repeat("あいうえお", 40) // 200 UTF-16 units
	out := TruncateUTF16(long, 127)
	if n := len(utf16.Encode([]rune(out))); n > 127 {
		t.Fatalf("encoded length = %d, want <= 127", n)
	}
	// Surrogate pair safety (emoji takes 2 UTF-16 units)
	emojis := strings.Repeat("🎫", 10)
	cut := TruncateUTF16(emojis, 5)
	if n := len(utf16.Encode([]rune(cut))); n != 4 {
		t.Fatalf("surrogate-safe cut length = %d, want 4", n)
	}
}

func TestRenderIconPNGAllStates(t *testing.T) {
	for _, st := range []StatusState{StateUnknown, StateRunning, StateDegraded, StateStopped} {
		data, err := RenderIconPNG(st)
		if err != nil {
			t.Fatalf("RenderIconPNG(%v) failed: %v", st, err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("png.Decode(%v) failed: %v", st, err)
		}
		if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
			t.Fatalf("icon size = %dx%d, want 32x32", b.Dx(), b.Dy())
		}
	}
}

func TestBuildCommandsAndEditorResolution(t *testing.T) {
	ctl := `C:\Program Files\otokuman\otokuman-ctl.ps1`
	spec := BuildCtlCommand(ctl, "-ReloadConfig", true, false, true)
	if spec.Executable != "powershell.exe" || !spec.Elevate {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if !strings.Contains(spec.Args, `'C:\Program Files\otokuman\otokuman-ctl.ps1' -ReloadConfig`) {
		t.Fatalf("Args missing quoted ctl path: %s", spec.Args)
	}

	// Single quote in path is doubled safely for PowerShell
	q := PSQuoteSingle(`C:\O'Brien\otokuman-ctl.ps1`)
	if q != `'C:\O''Brien\otokuman-ctl.ps1'` {
		t.Fatalf("PSQuoteSingle = %s", q)
	}

	// Fallback to notepad.exe when unassociated or OpenWith.exe
	ed1 := ResolveEditorCommand("", `C:\ProgramData\otokuman\config.yaml`)
	if ed1.Executable != "notepad.exe" || !ed1.Elevate {
		t.Fatalf("empty assoc = %+v, want elevated notepad.exe", ed1)
	}
	ed2 := ResolveEditorCommand(`C:\Windows\System32\OpenWith.exe`, `C:\ProgramData\otokuman\config.yaml`)
	if ed2.Executable != "notepad.exe" {
		t.Fatalf("OpenWith assoc = %+v, want notepad.exe fallback", ed2)
	}
	ed3 := ResolveEditorCommand(`C:\Users\me\AppData\Local\Programs\Microsoft VS Code\Code.exe`, `C:\ProgramData\otokuman\config.yaml`)
	if !strings.HasSuffix(ed3.Executable, "Code.exe") || !ed3.Elevate {
		t.Fatalf("VS Code assoc = %+v", ed3)
	}
}
