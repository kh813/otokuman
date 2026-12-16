package security

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"otokuman/internal/api"
	"otokuman/internal/auth"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

func TestSecurityAPIAndBasicAuthMiddlewareEndToEnd(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	layout := paths.Layout{InstallDir: tmp, DataDir: tmp}
	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	fc := clock.NewFixed(time.Date(2026, 12, 17, 7, 30, 0, 0, clock.JST()))
	if _, _, err := database.Migrate(ctx, layout.BackupsDir(), fc); err != nil {
		t.Fatal(err)
	}

	r := repo.New(database, fc)
	verifier := auth.NewVerifier(cfg.Auth, auth.WithClock(fc))
	basicLock := auth.NewBasicLockManager(cfg.Auth, database, fc)
	secSvc := NewService(layout, cfg, basicLock, nil)

	srv := api.NewServer(cfg, r, verifier, nil,
		api.WithBasicLock(basicLock),
		api.WithSecurityHandler(secSvc),
	)

	doReq := func(method, path, body, user, pass string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Host = "127.0.0.1:8080"
		req.RemoteAddr = "127.0.0.1:54321"
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://127.0.0.1:8080")
			req.Header.Set(api.HeaderRequestedWith, "XMLHttpRequest")
		}
		if user != "" || pass != "" {
			req.SetBasicAuth(user, pass)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Enable password lock via API
	rec := doReq(http.MethodPut, "/api/security/password", `{"username":"owner","password":"pass-word-123"}`, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT password = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "pass-word-123") || strings.Contains(rec.Body.String(), "pbkdf2_sha256") {
		t.Fatalf("password/hash leaked in response: %s", rec.Body.String())
	}

	// 2. Unauthenticated /api/vouchers now returns 401 with WWW-Authenticate: Basic
	unauth := doReq(http.MethodGet, "/api/vouchers", "", "", "")
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/vouchers = %d, want 401", unauth.Code)
	}
	if !strings.Contains(unauth.Header().Get("WWW-Authenticate"), "Basic realm=") {
		t.Fatalf("missing WWW-Authenticate Basic header: %q", unauth.Header().Get("WWW-Authenticate"))
	}

	// 3. /healthz stays accessible without Basic auth for local monitors
	hz := doReq(http.MethodGet, "/healthz", "", "", "")
	if hz.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", hz.Code)
	}

	// 4. Valid Basic auth succeeds (including HTTPS Origin header for CSRF)
	authed := doReq(http.MethodGet, "/api/security/status", "", "owner", "pass-word-123")
	if authed.Code != http.StatusOK {
		t.Fatalf("authenticated GET /api/security/status = %d: %s", authed.Code, authed.Body.String())
	}
	if strings.Contains(authed.Body.String(), "pass-word-123") || strings.Contains(authed.Body.String(), "pbkdf2_sha256") {
		t.Fatalf("status leaked secret: %s", authed.Body.String())
	}

	// 5. Enable TLS with auto self-signed certificate via API
	tlsBad := doReq(http.MethodPut, "/api/security/tls", `{"enabled":true,"cert_file":"only-cert.crt","key_file":""}`, "owner", "pass-word-123")
	if tlsBad.Code != http.StatusBadRequest {
		t.Fatalf("partial custom cert should return 400, got %d", tlsBad.Code)
	}

	tlsOK := doReq(http.MethodPut, "/api/security/tls", `{"enabled":true,"cert_file":"","key_file":""}`, "owner", "pass-word-123")
	if tlsOK.Code != http.StatusOK {
		t.Fatalf("PUT /api/security/tls = %d: %s", tlsOK.Code, tlsOK.Body.String())
	}
	var tlsResp struct {
		OK  bool `json:"ok"`
		TLS struct {
			Enabled      bool   `json:"enabled"`
			IsSelfSigned bool   `json:"is_self_signed"`
			CertFile     string `json:"cert_file"`
		} `json:"tls"`
	}
	if err := json.Unmarshal(tlsOK.Body.Bytes(), &tlsResp); err != nil {
		t.Fatal(err)
	}
	if !tlsResp.OK || !tlsResp.TLS.Enabled || !tlsResp.TLS.IsSelfSigned || filepath.Clean(tlsResp.TLS.CertFile) != filepath.Clean(layout.SelfSignedCertFile()) {
		t.Fatalf("unexpected TLS response: %+v", tlsResp)
	}

	// Reload config.yaml from disk and verify server.tls.enabled persisted
	reloadedCfg, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil || !reloadedCfg.Server.TLS.Enabled {
		t.Fatalf("reloaded config TLS enabled = (%v, %v), want true", reloadedCfg.Server.TLS.Enabled, err)
	}

	// 6. Regenerate self-signed cert
	regen := doReq(http.MethodPost, "/api/security/tls/regenerate", `{}`, "owner", "pass-word-123")
	if regen.Code != http.StatusOK {
		t.Fatalf("POST /api/security/tls/regenerate = %d: %s", regen.Code, regen.Body.String())
	}

	// 7. Disable password lock requires matching current password
	disBad := doReq(http.MethodDelete, "/api/security/password", `{"current_password":"wrong"}`, "owner", "pass-word-123")
	if disBad.Code != http.StatusBadRequest {
		t.Fatalf("DELETE password with wrong current_password = %d, want 400", disBad.Code)
	}
	disOK := doReq(http.MethodDelete, "/api/security/password", `{"current_password":"pass-word-123"}`, "owner", "pass-word-123")
	if disOK.Code != http.StatusOK {
		t.Fatalf("DELETE password = %d: %s", disOK.Code, disOK.Body.String())
	}

	// 8. Unauthenticated access works again once disabled
	afterDis := doReq(http.MethodGet, "/api/vouchers", "", "", "")
	if afterDis.Code != http.StatusOK {
		t.Fatalf("GET /api/vouchers after disable = %d, want 200", afterDis.Code)
	}
}
