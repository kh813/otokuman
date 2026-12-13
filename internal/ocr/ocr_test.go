package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/oned"
	"github.com/makiuchi-d/gozxing/qrcode"

	"otokuman/internal/config"
	"otokuman/internal/domain"
)

func strp(s string) *string { return &s }

func TestNormalizeDateJapaneseAndWareki(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"2027年3月31日まで", "2027-03-31", false},
		{"２０２７年０３月３１日", "2027-03-31", false},
		{"令和9年3月31日まで", "2027-03-31", false},
		{"令和元年5月1日", "2019-05-01", false},
		{"R9.3.31", "2027-03-31", false},
		{"平成31年4月30日", "2019-04-30", false},
		{"2027/12/1", "2027-12-01", false},
		{"2027年2月末", "2027-02-28", false},
		{"2028年2月末", "2028-02-29", false}, // leap year
		{"令和9年3月末", "2027-03-31", false},
		{"2027-02-30", "", true},
		{"有効期限なし", "", true},
	}

	for _, tc := range cases {
		got, err := NormalizeDate(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeDate(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("NormalizeDate(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
}

func TestNormalizeAmount(t *testing.T) {
	cases := []struct {
		in       string
		hint     string
		wantAmt  int64
		wantUnit string
		wantKind domain.VoucherKind
		wantErr  bool
	}{
		{"10,000円", "", 10000, "円", domain.KindAmount, false},
		{"１０，０００円", "", 10000, "円", domain.KindAmount, false},
		{"5,000ポイント", "", 5000, "pt", domain.KindPoints, false},
		{"3000pt", "", 3000, "pt", domain.KindPoints, false},
		{"3枚", "", 3, "枚", domain.KindTicket, false},
		{"2回", "", 2, "回", domain.KindTicket, false},
		{"0円", "", 0, "", "", true},
		{"-500円", "", 0, "", "", true},
		{"100.5円", "", 0, "", "", true},
		{"不明", "", 0, "", "", true},
	}

	for _, tc := range cases {
		amt, unit, kind, err := NormalizeAmount(tc.in, tc.hint)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeAmount(%q) succeeded (%d), want error", tc.in, amt)
			}
			continue
		}
		if err != nil || amt != tc.wantAmt || unit != tc.wantUnit || kind != tc.wantKind {
			t.Errorf("NormalizeAmount(%q) = (%d,%q,%q,%v), want (%d,%q,%q,nil)",
				tc.in, amt, unit, kind, err, tc.wantAmt, tc.wantUnit, tc.wantKind)
		}
	}
}

func TestValidateAndNormalizeRules(t *testing.T) {
	validCats := []string{"外食・飲食", "交通", "その他"}
	raw := &RawExtraction{
		Issuer:        strp("テスト食品"),
		Title:         strp("食事券"),
		Kind:          "amount",
		AmountText:    strp("5,000円"),
		ExpiresText:   strp("2026年12月01日まで"), // past relative to 2026-12-13
		Code:          strp("VLM-CODE-123"),
		CategoryGuess: strp("存在しないカテゴリ"),
		RawText:       "秘匿PIN:9876",
	}

	// Without barcode: VLM code must be marked needs_review
	res := ValidateAndNormalize(raw, BarcodeResult{}, validCats, "2026-12-13")
	if res.CategoryGuess != "" {
		t.Fatalf("unknown category should be cleared, got %q", res.CategoryGuess)
	}
	if !res.NeedsReview["code"] || res.CodeSource != "vlm" {
		t.Fatalf("VLM code must require review: %+v", res)
	}
	if !res.NeedsReview["expires_at"] || len(res.Warnings) == 0 {
		t.Fatalf("past expiry should warn and require review: %+v", res)
	}

	// With barcode: barcode takes priority over VLM and does not force code review
	resBC := ValidateAndNormalize(raw, BarcodeResult{Found: true, Code: "BARCODE-999", Format: "QR"}, validCats, "2026-12-13")
	if resBC.Code != "BARCODE-999" || resBC.CodeFormat != "QR" || resBC.CodeSource != "barcode" || resBC.NeedsReview["code"] {
		t.Fatalf("barcode should override VLM code: %+v", resBC)
	}

	// Persisted JSON omits raw_text by default (spec 7.6)
	persisted := MarshalPersistedJSON(raw, false)
	if strings.Contains(persisted, "秘匿PIN:9876") {
		t.Fatalf("raw_text leaked into persisted OCR JSON: %s", persisted)
	}
	persistedDebug := MarshalPersistedJSON(raw, true)
	if !strings.Contains(persistedDebug, "秘匿PIN:9876") {
		t.Fatalf("expected raw_text when saveRawText=true")
	}
}

func TestBarcodeScanningQRAndCode128(t *testing.T) {
	// Generate synthetic QR code image
	qrWriter := qrcode.NewQRCodeWriter()
	bm, err := qrWriter.Encode("VOUCHER-QR-20261213", gozxing.BarcodeFormat_QR_CODE, 240, 240, nil)
	if err != nil {
		t.Fatal(err)
	}
	var qrBuf bytes.Buffer
	if err := png.Encode(&qrBuf, bitMatrixToImage(bm, 16)); err != nil {
		t.Fatal(err)
	}
	qrRes := ScanBarcode(qrBuf.Bytes())
	if !qrRes.Found || qrRes.Code != "VOUCHER-QR-20261213" || qrRes.Format != "QR" {
		t.Fatalf("QR scan failed: %+v", qrRes)
	}

	// Generate synthetic Code128 barcode image
	c128Writer := oned.NewCode128Writer()
	bm1d, err := c128Writer.Encode("123456789012", gozxing.BarcodeFormat_CODE_128, 360, 120, nil)
	if err != nil {
		t.Fatal(err)
	}
	var c128Buf bytes.Buffer
	if err := png.Encode(&c128Buf, bitMatrixToImage(bm1d, 20)); err != nil {
		t.Fatal(err)
	}
	c128Res := ScanBarcode(c128Buf.Bytes())
	if !c128Res.Found || c128Res.Code != "123456789012" || c128Res.Format != "CODE128" {
		t.Fatalf("Code128 scan failed: %+v", c128Res)
	}
}

func bitMatrixToImage(bm *gozxing.BitMatrix, margin int) image.Image {
	w, h := bm.GetWidth(), bm.GetHeight()
	img := image.NewRGBA(image.Rect(0, 0, w+margin*2, h+margin*2))
	for y := 0; y < h+margin*2; y++ {
		for x := 0; x < w+margin*2; x++ {
			img.Set(x, y, color.White)
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if bm.Get(x, y) {
				img.Set(x+margin, y+margin, color.Black)
			}
		}
	}
	return img
}

func TestOllamaProviderMockRetryTimeoutAndLoopback(t *testing.T) {
	// Reject external base_url
	if _, err := NewProvider(config.OCRConfig{
		Provider: "ollama",
		BaseURL:  "https://external-llm.example.com",
		Model:    "qwen2.5vl:7b",
	}, nil); err == nil {
		t.Fatal("expected external OCR base_url to be rejected")
	}

	var calls atomic.Int32
	var mode atomic.Int32 // 0=ok, 1=malformed-then-ok, 2=always-malformed, 3=slow-timeout

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{{"name": "qwen2.5vl:7b"}},
			})
		case "/api/chat":
			n := calls.Add(1)
			switch mode.Load() {
			case 0:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"message": map[string]any{
						"content": `{"issuer":"○○外食","title":"食事券","kind":"amount","amount_text":"3,000円","valid_from_text":null,"expires_text":"令和9年3月31日まで","code":"ABC123","conditions":"全店","category_guess":"外食・飲食","raw_text":"raw"}`,
					},
				})
			case 1:
				if n == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"content": "{broken json"}})
				} else {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"message": map[string]any{
							"content": `{"issuer":"リトライ成功社","title":"優待券","kind":"ticket","amount_text":"2枚","valid_from_text":null,"expires_text":null,"code":null,"conditions":null,"category_guess":null,"raw_text":""}`,
						},
					})
				}
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"content": "not json at all"}})
			case 3:
				time.Sleep(300 * time.Millisecond)
				w.WriteHeader(http.StatusOK)
			}
		}
	}))
	defer srv.Close()

	p, err := NewProvider(config.OCRConfig{
		Provider:   "ollama",
		BaseURL:    srv.URL,
		Model:      "qwen2.5vl:7b",
		TimeoutSec: 5,
		KeepAlive:  "5m",
	}, nil)
	if err != nil {
		t.Fatalf("NewProvider failed: %v", err)
	}

	// Ready check passes for installed model
	if ready, _ := p.CheckReady(context.Background()); !ready {
		t.Fatal("expected CheckReady=true for installed model")
	}
	// Missing model reports not ready
	pMissing, _ := NewProvider(config.OCRConfig{Provider: "ollama", BaseURL: srv.URL, Model: "missing-model"}, nil)
	if ready, detail := pMissing.CheckReady(context.Background()); ready || !strings.Contains(detail, "missing-model") {
		t.Fatalf("expected missing model check to report false, got (%v, %q)", ready, detail)
	}

	// Normal extraction
	raw, model, err := p.Extract(context.Background(), []byte("dummyjpeg"), []string{"外食・飲食"})
	if err != nil || model != "qwen2.5vl:7b" || raw == nil || deref(raw.Issuer) != "○○外食" {
		t.Fatalf("normal Extract failed: raw=%+v model=%q err=%v", raw, model, err)
	}

	// Malformed JSON -> 1 retry succeeds
	calls.Store(0)
	mode.Store(1)
	raw, _, err = p.Extract(context.Background(), []byte("dummyjpeg"), []string{"外食・飲食"})
	if err != nil || calls.Load() != 2 || deref(raw.Issuer) != "リトライ成功社" {
		t.Fatalf("retry Extract failed: calls=%d raw=%+v err=%v", calls.Load(), raw, err)
	}

	// Always malformed -> stops after 2 attempts (1 initial + 1 retry)
	calls.Store(0)
	mode.Store(2)
	if _, _, err := p.Extract(context.Background(), []byte("dummyjpeg"), []string{"外食・飲食"}); err == nil || calls.Load() != 2 {
		t.Fatalf("expected failure after 2 attempts, calls=%d err=%v", calls.Load(), err)
	}

	// Timeout
	mode.Store(3)
	ctxShort, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := p.Extract(ctxShort, []byte("dummyjpeg"), []string{"外食・飲食"}); err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestOpenAICompatProviderMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		case "/v1/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"content": `{"issuer":"OpenVINO社","title":"ポイント券","kind":"points","amount_text":"1,000pt","valid_from_text":null,"expires_text":"2027-01-31","code":null,"conditions":null,"category_guess":null,"raw_text":""}`,
					},
				}},
			})
		}
	}))
	defer srv.Close()

	p, err := NewProvider(config.OCRConfig{
		Provider: "openai_compat",
		BaseURL:  srv.URL,
		Model:    "local-vlm",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ready, _ := p.CheckReady(context.Background()); !ready {
		t.Fatal("expected openai_compat CheckReady=true")
	}
	raw, _, err := p.Extract(context.Background(), []byte("img"), nil)
	if err != nil || deref(raw.Issuer) != "OpenVINO社" {
		t.Fatalf("openai_compat Extract failed: %+v %v", raw, err)
	}
}
