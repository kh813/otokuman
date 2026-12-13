package ocr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"otokuman/internal/config"
	"otokuman/internal/domain"
)

func TestParseVoucherLinesJapaneseDiningVoucher(t *testing.T) {
	lines := []OCRLine{
		{Text: "株式会社サンプルフーズ", Score: 0.99, X: 20, Y: 30, Height: 28},
		{Text: "株主優待お食事券", Score: 0.98, X: 20, Y: 70, Height: 42},
		{Text: "¥1,000", Score: 0.99, X: 200, Y: 130, Height: 64},
		{Text: "有効期間: 2026年6月1日〜令和8年11月30日", Score: 0.96, X: 20, Y: 220, Height: 22},
		{Text: "No. AB12-3456-7890", Score: 0.95, X: 20, Y: 260, Height: 20},
		{Text: "※3,000円以上お買い上げで1枚ご利用いただけます。", Score: 0.94, X: 20, Y: 300, Height: 18},
		{Text: "※お釣りは出ません。", Score: 0.94, X: 20, Y: 330, Height: 18},
	}

	cats := []string{"飲食", "買い物", "交通"}
	raw := ParseVoucherLines(lines, cats)
	norm := ValidateAndNormalize(raw, BarcodeResult{}, cats, "2026-07-01")

	if norm.Issuer != "株式会社サンプルフーズ" {
		t.Errorf("Issuer = %q, want 株式会社サンプルフーズ", norm.Issuer)
	}
	if norm.Title != "株主優待お食事券" {
		t.Errorf("Title = %q, want 株主優待お食事券", norm.Title)
	}
	if norm.Kind != domain.KindAmount {
		t.Errorf("Kind = %q, want amount", norm.Kind)
	}
	if norm.InitialAmount == nil || *norm.InitialAmount != 1000 {
		t.Errorf("InitialAmount = %v, want 1000 (must NOT pick 3000 from condition line)", norm.InitialAmount)
	}
	if norm.ValidFrom != "2026-06-01" {
		t.Errorf("ValidFrom = %q, want 2026-06-01", norm.ValidFrom)
	}
	if norm.ExpiresAt != "2026-11-30" {
		t.Errorf("ExpiresAt = %q, want 2026-11-30", norm.ExpiresAt)
	}
	if norm.Code != "AB12-3456-7890" {
		t.Errorf("Code = %q, want AB12-3456-7890", norm.Code)
	}
	if norm.CategoryGuess != "飲食" {
		t.Errorf("CategoryGuess = %q, want 飲食", norm.CategoryGuess)
	}
	if !strings.Contains(norm.Conditions, "お釣りは出ません") {
		t.Errorf("Conditions = %q, expected お釣りは出ません", norm.Conditions)
	}
}

func TestParseVoucherLinesPointsAndEraMonthEnd(t *testing.T) {
	lines := []OCRLine{
		{Text: "テストドラッグストア", Score: 0.97, X: 10, Y: 20, Height: 26},
		{Text: "会員限定ポイント券", Score: 0.97, X: 10, Y: 60, Height: 34},
		{Text: "500pt", Score: 0.99, X: 100, Y: 120, Height: 54},
		{Text: "有効期限 令和9年3月末日", Score: 0.96, X: 10, Y: 190, Height: 20},
	}
	cats := []string{"飲食", "買い物"}
	raw := ParseVoucherLines(lines, cats)
	norm := ValidateAndNormalize(raw, BarcodeResult{}, cats, "2026-07-01")

	if norm.Kind != domain.KindPoints {
		t.Errorf("Kind = %q, want points", norm.Kind)
	}
	if norm.InitialAmount == nil || *norm.InitialAmount != 500 {
		t.Errorf("InitialAmount = %v, want 500", norm.InitialAmount)
	}
	if norm.Unit != "pt" {
		t.Errorf("Unit = %q, want pt", norm.Unit)
	}
	if norm.ExpiresAt != "2027-03-31" {
		t.Errorf("ExpiresAt = %q, want 2027-03-31", norm.ExpiresAt)
	}
	if norm.CategoryGuess != "買い物" {
		t.Errorf("CategoryGuess = %q, want 買い物", norm.CategoryGuess)
	}
}

func TestRapidOCRProviderFactoryAndMockSubprocess(t *testing.T) {
	// NewProvider must allow rapidocr without requiring an HTTP base_url
	p, err := NewProvider(config.OCRConfig{Provider: "rapidocr"}, nil)
	if err != nil {
		t.Fatalf("NewProvider(rapidocr) failed: %v", err)
	}
	if _, ok := p.(*RapidOCRProvider); !ok {
		t.Fatalf("expected *RapidOCRProvider, got %T", p)
	}

	if runtime.GOOS == "windows" {
		return // Shell-script mock subprocess test runs on POSIX; Windows tests real config/parser above
	}

	tmp := t.TempDir()
	fakePy := filepath.Join(tmp, "fake-python")
	script := `#!/bin/sh
if [ "$4" = "--check" ]; then
  echo '{"ok":true,"engine":"rapidocr_onnxruntime"}'
  exit 0
fi
echo '{"ok":true,"engine":"rapidocr_onnxruntime","lines":[{"text":"株式会社モック珈琲","score":0.99,"x":10,"y":10,"height":30},{"text":"株主優待券","score":0.99,"x":10,"y":50,"height":36},{"text":"500円","score":0.99,"x":80,"y":110,"height":50},{"text":"有効期限 2027/05/31","score":0.97,"x":10,"y":180,"height":20}]}'
`
	if err := os.WriteFile(fakePy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	rp := NewRapidOCRProvider(config.OCRConfig{
		Provider:   "rapidocr",
		PythonBin:  fakePy,
		TimeoutSec: 15,
	}, nil)
	ready, detail := rp.CheckReady(context.Background())
	if !ready || !strings.Contains(detail, "rapidocr_onnxruntime") {
		t.Fatalf("CheckReady = (%v, %q), want ready", ready, detail)
	}

	raw, engine, err := rp.Extract(context.Background(), []byte("fake-jpeg"), []string{"飲食"})
	if err != nil {
		t.Fatalf("Extract failed: %v", err)
	}
	if engine != "rapidocr_onnxruntime" {
		t.Errorf("engine = %q, want rapidocr_onnxruntime", engine)
	}
	norm := ValidateAndNormalize(raw, BarcodeResult{}, []string{"飲食"}, "2026-07-01")
	if norm.Issuer != "株式会社モック珈琲" || norm.InitialAmount == nil || *norm.InitialAmount != 500 || norm.ExpiresAt != "2027-05-31" {
		t.Fatalf("unexpected normalized result: %+v", norm)
	}

	// Hybrid mode: RapidOCR transcribes text -> Ollama text-only LLM classifies issuer/amount/points (NO images sent!)
	sawTextOnlyChat := false
	ollamaMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:3b"}]}`))
		case "/api/chat":
			var reqBody map[string]any
			if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
				t.Errorf("failed to decode chat req: %v", err)
			}
			msgs, _ := reqBody["messages"].([]any)
			if len(msgs) == 1 {
				m0, _ := msgs[0].(map[string]any)
				if _, hasImages := m0["images"]; hasImages {
					t.Errorf("hybrid Ollama text analysis must NOT send images payload")
				}
				content, _ := m0["content"].(string)
				if strings.Contains(content, "株式会社モック珈琲") {
					sawTextOnlyChat = true
				}
			}
			_, _ = w.Write([]byte(`{"message":{"content":"{\"issuer\":\"モック珈琲グループ\",\"title\":\"株主優待ドリンク券\",\"kind\":\"points\",\"amount_text\":\"500pt\",\"valid_from_text\":null,\"expires_text\":\"2027年5月31日\",\"code\":null,\"conditions\":\"店内飲食のみ\",\"category_guess\":\"飲食\"}"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ollamaMock.Close()

	rpHybrid := NewRapidOCRProvider(config.OCRConfig{
		Provider:   "rapidocr",
		PythonBin:  fakePy,
		BaseURL:    ollamaMock.URL,
		Model:      "qwen2.5:3b",
		TimeoutSec: 15,
	}, nil)
	hReady, hDetail := rpHybrid.CheckReady(context.Background())
	if !hReady || !strings.Contains(hDetail, "Ollama分析: qwen2.5:3b") {
		t.Fatalf("hybrid CheckReady = (%v, %q), want Ollama分析", hReady, hDetail)
	}
	hRaw, hEngine, err := rpHybrid.Extract(context.Background(), []byte("fake-jpeg"), []string{"飲食"})
	if err != nil {
		t.Fatalf("hybrid Extract failed: %v", err)
	}
	if !sawTextOnlyChat {
		t.Fatal("expected hybrid Extract to send transcribed OCR text to Ollama /api/chat")
	}
	if hEngine != "rapidocr_onnxruntime+qwen2.5:3b" {
		t.Errorf("hybrid engine = %q, want rapidocr_onnxruntime+qwen2.5:3b", hEngine)
	}
	hNorm := ValidateAndNormalize(hRaw, BarcodeResult{}, []string{"飲食"}, "2026-07-01")
	if hNorm.Issuer != "モック珈琲グループ" || hNorm.Kind != domain.KindPoints || hNorm.InitialAmount == nil || *hNorm.InitialAmount != 500 {
		t.Fatalf("unexpected hybrid normalized result: %+v", hNorm)
	}

	// Fallback: if Ollama is unreachable, hybrid mode must seamlessly fall back to Go rule parser
	ollamaMock.Close()
	fbRaw, fbEngine, err := rpHybrid.Extract(context.Background(), []byte("fake-jpeg"), []string{"飲食"})
	if err != nil {
		t.Fatalf("hybrid fallback Extract failed: %v", err)
	}
	if fbEngine != "rapidocr_onnxruntime" {
		t.Errorf("fallback engine = %q, want rapidocr_onnxruntime", fbEngine)
	}
	fbNorm := ValidateAndNormalize(fbRaw, BarcodeResult{}, []string{"飲食"}, "2026-07-01")
	if fbNorm.Issuer != "株式会社モック珈琲" || fbNorm.InitialAmount == nil || *fbNorm.InitialAmount != 500 {
		t.Fatalf("unexpected fallback result: %+v", fbNorm)
	}
}

func TestRapidOCRAutoDetectAdjacentInstallDirVenv(t *testing.T) {
	tmp := t.TempDir()
	installDir := filepath.Join(tmp, "install-otokuman")
	dataDir := filepath.Join(tmp, "data-otokuman")
	var expectedPy string
	if runtime.GOOS == "windows" {
		expectedPy = filepath.Join(installDir, "venv", "Scripts", "python.exe")
	} else {
		expectedPy = filepath.Join(installDir, "venv", "bin", "python3")
	}
	if err := os.MkdirAll(filepath.Dir(expectedPy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(expectedPy, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTOKUMAN_INSTALL_DIR", installDir)
	t.Setenv("OTOKUMAN_DATA_DIR", dataDir)

	// Case 1: python_bin empty -> auto-detect INSTALL_DIR/venv
	rp := NewRapidOCRProvider(config.OCRConfig{Provider: "rapidocr"}, nil)
	got := rp.resolvePythonBin()
	if got != expectedPy {
		t.Fatalf("resolvePythonBin() = %q, want %q (adjacent to Go binary in INSTALL_DIR/venv)", got, expectedPy)
	}

	// Case 2: python_bin points to a stale/nonexistent path -> must still fall back to INSTALL_DIR/venv!
	rpStale := NewRapidOCRProvider(config.OCRConfig{
		Provider:  "rapidocr",
		PythonBin: filepath.Join(tmp, "nonexistent", "python"),
	}, nil)
	gotStale := rpStale.resolvePythonBin()
	if gotStale != expectedPy {
		t.Fatalf("resolvePythonBin() with stale config = %q, want %q", gotStale, expectedPy)
	}
}
