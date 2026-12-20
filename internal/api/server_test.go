package api

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"otokuman/internal/auth"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/repo"
)

type stubOllamaChecker struct {
	ready  bool
	detail string
}

func (s stubOllamaChecker) CheckReady(ctx context.Context) (bool, string) {
	return s.ready, s.detail
}

func setupTestServer(t *testing.T, authMode string) (*Server, string, *clock.FixedClock) {
	t.Helper()
	tmp := t.TempDir()
	database, err := db.Open(filepath.Join(tmp, "app_data.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, clock.JST())
	fc := clock.NewFixed(now)
	if _, _, err := database.Migrate(context.Background(), "", fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	cfg := config.Default()
	cfg.Server.PublicURL = "https://vouchers.example.com"
	cfg.Auth.Mode = authMode
	cfg.Auth.TeamDomain = "myteam.cloudflareaccess.com"
	cfg.Auth.Audience = "test-aud"

	var validToken string
	var verifier *auth.Verifier
	if authMode == "cf_access" {
		priv, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			eb := big.NewInt(int64(priv.PublicKey.E)).Bytes()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kid": "k1", "kty": "RSA", "alg": "RS256", "use": "sig",
					"n": base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
					"e": base64.RawURLEncoding.EncodeToString(eb),
				}},
			})
		}))
		t.Cleanup(jwksSrv.Close)

		verifier = auth.NewVerifier(cfg.Auth, auth.WithJWKSURL(jwksSrv.URL), auth.WithClock(fc))
		hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "k1"})
		pay, _ := json.Marshal(map[string]any{
			"iss": "https://myteam.cloudflareaccess.com",
			"aud": []string{"test-aud"},
			"sub": "u1",
			"exp": now.Unix() + 3600,
		})
		si := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
		h := sha256.Sum256([]byte(si))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, h[:])
		validToken = si + "." + base64.RawURLEncoding.EncodeToString(sig)
	} else {
		verifier = auth.NewVerifier(cfg.Auth, auth.WithClock(fc))
	}

	srv := NewServer(cfg, repository, verifier, nil,
		WithOllamaChecker(stubOllamaChecker{ready: false, detail: "Ollama に接続できません"}),
	)
	return srv, validToken, fc
}

func doReq(srv http.Handler, method, path, body, token, origin string, withCSRF bool) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		r.Header.Set(auth.HeaderAccessJWT, token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if withCSRF {
		r.Header.Set(HeaderRequestedWith, "otokuman")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, r)
	return rec
}

func TestAuthCSRFMaintenanceAndHealth(t *testing.T) {
	srv, tok, _ := setupTestServer(t, "cf_access")

	// 1. /healthz works without JWT even when Ollama is down (spec section 10)
	rec := doReq(srv, http.MethodGet, "/healthz", "", "", "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", rec.Code)
	}
	// Security headers present
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("missing security headers: %+v", rec.Header())
	}

	// 2. /readyz reports ocr_ready=false, status=degraded
	rec = doReq(srv, http.MethodGet, "/readyz", "", "", "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ocr_ready":false`) {
		t.Fatalf("/readyz = %d %s", rec.Code, rec.Body.String())
	}

	// 3. API without JWT -> 401
	rec = doReq(srv, http.MethodGet, "/api/vouchers", "", "", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no JWT = %d, want 401", rec.Code)
	}

	// 4. API with invalid JWT -> 401
	rec = doReq(srv, http.MethodGet, "/api/vouchers", "", "invalid.jwt.token", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad JWT = %d, want 401", rec.Code)
	}

	// 5. Direct /uploads/ access is blocked (404, never static)
	rec = doReq(srv, http.MethodGet, "/uploads/images/secret.jpg", "", tok, "", false)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/uploads/ = %d, want 404", rec.Code)
	}

	// 6. State-changing request without CSRF header -> 403
	createBody := `{"issuer":"A社","title":"食事券","kind":"amount","initial_amount":5000,"unit":"円"}`
	rec = doReq(srv, http.MethodPost, "/api/vouchers", createBody, tok, "https://vouchers.example.com", false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF header = %d, want 403", rec.Code)
	}

	// 7. State-changing request with evil Origin -> 403
	rec = doReq(srv, http.MethodPost, "/api/vouchers", createBody, tok, "https://evil.example.net", true)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil Origin = %d, want 403", rec.Code)
	}

	// 8. Maintenance mode blocks writes with 503 while GET works
	srv.SetMaintenance(true)
	rec = doReq(srv, http.MethodPost, "/api/vouchers", createBody, tok, "https://vouchers.example.com", true)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("maintenance POST = %d, want 503", rec.Code)
	}
	rec = doReq(srv, http.MethodGet, "/api/vouchers", "", tok, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("maintenance GET = %d, want 200", rec.Code)
	}
	srv.SetMaintenance(false)
}

func TestFullAPILifecycle(t *testing.T) {
	srv, tok, _ := setupTestServer(t, "cf_access")
	origin := "https://vouchers.example.com"

	// Create voucher
	rec := doReq(srv, http.MethodPost, "/api/vouchers",
		`{"issuer":"テスト電鉄","title":"株主優待ポイント","kind":"points","initial_amount":10000,"unit":"pt","expires_at":"2026-12-20"}`,
		tok, origin, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/vouchers = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Voucher struct {
			ID              int64 `json:"id"`
			RemainingAmount int64 `json:"remaining_amount"`
		} `json:"voucher"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Voucher.RemainingAmount != 10000 {
		t.Fatalf("remaining = %d, want 10000", created.Voucher.RemainingAmount)
	}

	// Split usage: 3000
	rec = doReq(srv, http.MethodPost, "/api/vouchers/1/usage", `{"entry_type":"use","amount":3000,"note":"乗車"}`, tok, origin, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST usage = %d %s", rec.Code, rec.Body.String())
	}
	var uResp struct {
		Usage struct {
			ID int64 `json:"id"`
		} `json:"usage"`
		Voucher struct {
			RemainingAmount int64  `json:"remaining_amount"`
			Status          string `json:"status"`
		} `json:"voucher"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &uResp)
	if uResp.Voucher.RemainingAmount != 7000 || uResp.Voucher.Status != "partially_used" {
		t.Fatalf("unexpected usage resp: %+v", uResp)
	}

	// Over-balance usage -> 400 with Japanese message
	rec = doReq(srv, http.MethodPost, "/api/vouchers/1/usage", `{"entry_type":"use","amount":99999}`, tok, origin, true)
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("残高が不足")) {
		t.Fatalf("over-balance = %d %s", rec.Code, rec.Body.String())
	}

	// Cancel usage -> remaining returns to 10000
	rec = doReq(srv, http.MethodPost, "/api/usage/1/cancel", `{"note":"取消テスト"}`, tok, origin, true)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"remaining_amount":10000`) {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}

	// Double cancel -> 400
	rec = doReq(srv, http.MethodPost, "/api/usage/1/cancel", `{}`, tok, origin, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("double cancel = %d, want 400", rec.Code)
	}

	// Close (abandoned) and reopen
	rec = doReq(srv, http.MethodPost, "/api/vouchers/1/close", `{"reason":"abandoned"}`, tok, origin, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status_label":"放棄"`) {
		t.Fatalf("close = %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(srv, http.MethodPost, "/api/vouchers/1/reopen", `{}`, tok, origin, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"available"`) {
		t.Fatalf("reopen = %d %s", rec.Code, rec.Body.String())
	}

	// Re-open, then use full amount with explicit usage date -> status becomes closed ("利用完了") and appears in status_counts
	rec = doReq(srv, http.MethodPost, "/api/vouchers/1/usage", `{"entry_type":"use","amount":10000,"used_at":"2026-12-13","note":"全額利用"}`, tok, origin, true)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"status_label":"利用完了"`) || !strings.Contains(rec.Body.String(), `"used_at":"2026-12-13"`) {
		t.Fatalf("full usage with date = %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(srv, http.MethodGet, "/api/vouchers?status=active", "", tok, "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status_counts":{"active":0,"closed":1,"all":1}`) {
		t.Fatalf("active list counts = %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(srv, http.MethodGet, "/api/vouchers?status=closed", "", tok, "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status_label":"利用完了"`) {
		t.Fatalf("closed list = %d %s", rec.Code, rec.Body.String())
	}

	// Category create & list
	rec = doReq(srv, http.MethodPost, "/api/categories", `{"name":"エンタメ","sort_order":70}`, tok, origin, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create category = %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(srv, http.MethodGet, "/api/categories", "", tok, "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "エンタメ") {
		t.Fatalf("list categories = %d %s", rec.Code, rec.Body.String())
	}

	// Soft delete voucher
	rec = doReq(srv, http.MethodDelete, "/api/vouchers/1", "", tok, origin, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(srv, http.MethodGet, "/api/vouchers", "", tok, "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"vouchers":[]`) {
		t.Fatalf("list after delete = %d %s", rec.Code, rec.Body.String())
	}
}

func TestLANIPAccessWithDefaultAuthNoneAndCSRF(t *testing.T) {
	srv, _, _ := setupTestServer(t, "none")

	// Same-origin POST via private LAN IP succeeds
	req := httptest.NewRequest(http.MethodPost, "http://192.168.1.50:8080/api/vouchers",
		strings.NewReader(`{"issuer":"LAN社","title":"食事券","kind":"amount","initial_amount":1000,"unit":"円"}`))
	req.Host = "192.168.1.50:8080"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://192.168.1.50:8080")
	req.Header.Set(HeaderRequestedWith, "otokuman")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("LAN IP POST = %d %s, want 201", rec.Code, rec.Body.String())
	}

	// Cross-origin POST from external site is still rejected (403)
	reqEvil := httptest.NewRequest(http.MethodPost, "http://192.168.1.50:8080/api/vouchers",
		strings.NewReader(`{"issuer":"Evil","title":"X","kind":"amount","initial_amount":100,"unit":"円"}`))
	reqEvil.Host = "192.168.1.50:8080"
	reqEvil.Header.Set("Content-Type", "application/json")
	reqEvil.Header.Set("Origin", "https://evil.example.net")
	reqEvil.Header.Set(HeaderRequestedWith, "otokuman")
	recEvil := httptest.NewRecorder()
	srv.ServeHTTP(recEvil, reqEvil)
	if recEvil.Code != http.StatusForbidden {
		t.Fatalf("evil origin POST = %d, want 403", recEvil.Code)
	}
}
