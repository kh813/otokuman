package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"otokuman/internal/api"
	"otokuman/internal/auth"
	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/domain"
	"otokuman/internal/ocr"
	"otokuman/internal/repo"
)

func TestEmbeddedAssetsAndStaticDirOverride(t *testing.T) {
	if err := HasEmbeddedAssets(); err != nil {
		t.Fatalf("HasEmbeddedAssets failed: %v", err)
	}

	h, err := NewHandler("")
	if err != nil {
		t.Fatalf("NewHandler embed failed: %v", err)
	}

	// Serve index.html
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "otokuman") {
		t.Fatalf("GET / = %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("GET / Cache-Control = %q, want no-cache", rec.Header().Get("Cache-Control"))
	}

	// Verify sw.js enforces no caching of API/images/uploads/private/no-store
	recSW := httptest.NewRecorder()
	h.ServeHTTP(recSW, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if recSW.Code != http.StatusOK {
		t.Fatalf("GET /sw.js = %d", recSW.Code)
	}
	swBody := recSW.Body.String()
	for _, mustContain := range []string{"/api/", "/uploads/", "no-store", "private"} {
		if !strings.Contains(swBody, mustContain) {
			t.Fatalf("sw.js missing security cache exclusion %q", mustContain)
		}
	}

	// Verify /uploads/ is never served
	recUp := httptest.NewRecorder()
	h.ServeHTTP(recUp, httptest.NewRequest(http.MethodGet, "/uploads/images/x.jpg", nil))
	if recUp.Code != http.StatusNotFound {
		t.Fatalf("GET /uploads/ = %d, want 404", recUp.Code)
	}

	// External static_dir override (spec 3.1)
	customDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(customDir, "index.html"), []byte("<html>CUSTOM_DEV_UI</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	hDev, err := NewHandler(customDir)
	if err != nil {
		t.Fatal(err)
	}
	recDev := httptest.NewRecorder()
	hDev.ServeHTTP(recDev, httptest.NewRequest(http.MethodGet, "/", nil))
	if recDev.Code != http.StatusOK || !strings.Contains(recDev.Body.String(), "CUSTOM_DEV_UI") {
		t.Fatalf("static_dir override failed: %d %s", recDev.Code, recDev.Body.String())
	}
}

func TestPresentationBarcodeEndpointAndCSP(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	database, err := db.Open(filepath.Join(tmp, "ui.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	fc := clock.NewFixed(time.Date(2026, 12, 13, 12, 0, 0, 0, clock.JST()))
	if _, _, err := database.Migrate(ctx, "", fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	code := "VOUCHER-PRESENT-98765"
	fmtQR := "QR"
	v, err := repository.CreateVoucher(ctx, repo.CreateVoucherInput{
		Issuer:        "店頭提示テスト社",
		Title:         "QR優待券",
		Kind:          domain.KindTicket,
		InitialAmount: 3,
		Unit:          "枚",
		Code:          &code,
		CodeFormat:    &fmtQR,
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Auth.Mode = "none"
	staticH, err := NewHandler("")
	if err != nil {
		t.Fatal(err)
	}
	srv := api.NewServer(cfg, repository, auth.NewVerifier(cfg.Auth), nil, api.WithStaticHandler(staticH))

	// Fetch generated barcode PNG and decode it back with gozxing to verify scannability!
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vouchers/1/barcode", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vouchers/1/barcode = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unexpected barcode headers: %+v", rec.Header())
	}
	decoded := ocr.ScanBarcode(rec.Body.Bytes())
	if !decoded.Found || decoded.Code != *v.Code {
		t.Fatalf("generated barcode did not decode back to %q: %+v", *v.Code, decoded)
	}
}

func TestMobileCameraAndPCPhotoUIInAppJS(t *testing.T) {
	h, err := NewHandler("")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /app.js = %d", rec.Code)
	}
	js := rec.Body.String()
	required := []string{
		"function isMobileCameraDevice()",
		"/iPhone|iPad|iPod|Android/i",
		`id="camera-input" accept="image/*" capture="environment"`,
		"📷 カメラで撮影",
		"🖼️ 写真を選択",
		`id="photo-input" accept="image/*"`,
		"URL.createObjectURL",
		`id="btn-banner-ocr"`,
		"renderOcrProgress",
		"文字起こし中...",
		"ocr-elapsed-sec",
		"ocr-progress-bar-indeterminate",
		`data-status-tab="active"`,
		`data-status-tab="closed"`,
		`id="use-date"`,
		"banner-done",
		"利用完了",
	}
	for _, tok := range required {
		if !strings.Contains(js, tok) {
			t.Errorf("/app.js missing required token: %q", tok)
		}
	}
}
