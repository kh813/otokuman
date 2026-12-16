package tlsutil

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"otokuman/internal/config"
	"otokuman/internal/paths"
)

func TestEnsureOrLoadSelfSignedAndReuse(t *testing.T) {
	tmp := t.TempDir()
	layout := paths.Layout{InstallDir: tmp, DataDir: tmp}

	// Disabled returns nil config
	tlsCfg, info, err := EnsureOrLoad(layout, config.TLSConfig{Enabled: false})
	if err != nil || tlsCfg != nil || info.Mode != "disabled" {
		t.Fatalf("disabled = (%v, %+v, %v)", tlsCfg, info, err)
	}

	// First call generates self-signed cert
	tlsCfg1, info1, err := EnsureOrLoad(layout, config.TLSConfig{Enabled: true})
	if err != nil {
		t.Fatalf("EnsureOrLoad self-signed failed: %v", err)
	}
	if tlsCfg1 == nil || tlsCfg1.MinVersion != tls.VersionTLS12 {
		t.Fatalf("expected TLS 1.2+ config")
	}
	if !info1.IsSelfSigned || info1.Mode != "self_signed" || !info1.Exists {
		t.Fatalf("unexpected info1: %+v", info1)
	}
	certBytes1, err := os.ReadFile(layout.SelfSignedCertFile())
	if err != nil {
		t.Fatal(err)
	}

	// Second call reuses existing cert without regenerating
	_, info2, err := EnsureOrLoad(layout, config.TLSConfig{Enabled: true})
	if err != nil {
		t.Fatalf("second EnsureOrLoad failed: %v", err)
	}
	certBytes2, err := os.ReadFile(layout.SelfSignedCertFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(certBytes1) != string(certBytes2) || info1.NotAfter != info2.NotAfter {
		t.Fatal("expected existing valid self-signed cert to be reused")
	}

	// Verify real TLS handshake works over HTTPS
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{
		Listener: ln,
		TLS:      tlsCfg1,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("tls-ok"))
		})},
	}
	srv.StartTLS()
	defer srv.Close()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("HTTPS GET failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestCustomCertificateOverride(t *testing.T) {
	tmp := t.TempDir()
	layout := paths.Layout{InstallDir: tmp, DataDir: tmp}

	customCert := filepath.Join(tmp, "custom", "site.crt")
	customKey := filepath.Join(tmp, "custom", "site.key")
	if err := generateSelfSignedCert(customCert, customKey); err != nil {
		t.Fatal(err)
	}

	tlsCfg, info, err := EnsureOrLoad(layout, config.TLSConfig{
		Enabled:  true,
		CertFile: customCert,
		KeyFile:  customKey,
	})
	if err != nil {
		t.Fatalf("custom cert load failed: %v", err)
	}
	if tlsCfg == nil || info.IsSelfSigned || info.Mode != "custom" {
		t.Fatalf("expected custom cert info, got %+v", info)
	}

	// Missing custom cert returns an error instead of silently overwriting
	if _, _, err := EnsureOrLoad(layout, config.TLSConfig{
		Enabled:  true,
		CertFile: filepath.Join(tmp, "missing.crt"),
		KeyFile:  filepath.Join(tmp, "missing.key"),
	}); err == nil {
		t.Fatal("expected error for missing custom certificate")
	}
}
