package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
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
	"otokuman/internal/ocr"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

func makeTestJPEG(t *testing.T, w, h int, exifOrientation uint16) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if exifOrientation == 0 {
		return raw
	}
	// Inject minimal APP1 EXIF segment right after SOI (FF D8)
	var tiff bytes.Buffer
	tiff.WriteString("MM")
	_ = binary.Write(&tiff, binary.BigEndian, uint16(42))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8)) // IFD0 offset
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1)) // 1 entry
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(3)) // SHORT
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1))
	_ = binary.Write(&tiff, binary.BigEndian, exifOrientation)
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0)) // next IFD

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segLen := uint16(len(payload) + 2)
	var app1 bytes.Buffer
	app1.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&app1, binary.BigEndian, segLen)
	app1.Write(payload)

	out := make([]byte, 0, len(raw)+app1.Len())
	out = append(out, raw[:2]...)
	out = append(out, app1.Bytes()...)
	out = append(out, raw[2:]...)
	return out
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProcessImageValidationExifResizeAndHEIC(t *testing.T) {
	// 1. Reject fake extension / text bytes
	if _, err := ProcessImage([]byte("not an image file at all"), 10<<20, 25_000_000, 1600); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("expected ErrUnsupportedFormat, got %v", err)
	}

	// 2. Reject HEIC with guidance
	heicFake := []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c', 0x00, 0x00, 0x00, 0x00}
	if _, err := ProcessImage(heicFake, 10<<20, 25_000_000, 1600); !errors.Is(err, ErrHEICNotSupported) {
		t.Fatalf("expected ErrHEICNotSupported, got %v", err)
	}

	// 3. Reject oversized file
	if _, err := ProcessImage(makeTestJPEG(t, 100, 100, 0), 10, 25_000_000, 1600); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}

	// 4. Reject image bomb (exceeds maxPixels)
	if _, err := ProcessImage(makeTestPNG(t, 200, 200), 10<<20, 10_000, 1600); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected ErrImageTooLarge, got %v", err)
	}

	// 5. EXIF orientation 6 (90 deg CW): 400x200 becomes 200x400, and EXIF APP1 is completely stripped
	withExif := makeTestJPEG(t, 400, 200, 6)
	if !bytes.Contains(withExif, []byte("Exif\x00\x00")) {
		t.Fatal("test fixture missing Exif header")
	}
	proc, err := ProcessImage(withExif, 10<<20, 25_000_000, 1600)
	if err != nil {
		t.Fatalf("ProcessImage with EXIF failed: %v", err)
	}
	if proc.Width != 200 || proc.Height != 400 {
		t.Fatalf("expected rotated 200x400, got %dx%d", proc.Width, proc.Height)
	}
	if bytes.Contains(proc.JPEGBytes, []byte("Exif\x00\x00")) {
		t.Fatal("EXIF metadata was not stripped from re-encoded JPEG")
	}

	// 6. Downsize to maxPx (2000x1000 -> 800x400 when maxPx=800)
	large := makeTestJPEG(t, 2000, 1000, 0)
	procResized, err := ProcessImage(large, 10<<20, 25_000_000, 800)
	if err != nil {
		t.Fatalf("ProcessImage resize failed: %v", err)
	}
	if procResized.Width != 800 || procResized.Height != 400 {
		t.Fatalf("expected resized 800x400, got %dx%d", procResized.Width, procResized.Height)
	}
}

type mockOCRProvider struct {
	fail bool
}

func (m *mockOCRProvider) CheckReady(ctx context.Context) (bool, string) {
	return !m.fail, "ok"
}

func (m *mockOCRProvider) Extract(ctx context.Context, jpegBytes []byte, categories []string) (*ocr.RawExtraction, string, error) {
	if m.fail {
		return nil, "mock-vlm", errors.New("mock ocr unavailable")
	}
	issuer := "モック飲食"
	title := "株主食事券"
	amt := "5,000円"
	exp := "令和9年3月31日まで"
	return &ocr.RawExtraction{
		Issuer:      &issuer,
		Title:       &title,
		Kind:        "amount",
		AmountText:  &amt,
		ExpiresText: &exp,
		RawText:     "秘匿テキスト",
	}, "mock-vlm", nil
}

func TestMediaUploadCommitCleanupAndOCRRateLimit(t *testing.T) {
	tmp := t.TempDir()
	layout := paths.Layout{InstallDir: filepath.Join(tmp, "install"), DataDir: filepath.Join(tmp, "data")}
	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}

	database, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	fc := clock.NewFixed(time.Date(2026, 12, 13, 10, 0, 0, 0, clock.JST()))
	if _, _, err := database.Migrate(context.Background(), "", fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	cfg := config.Default()
	cfg.Auth.Mode = "none"
	cfg.OCR.Model = "mock-vlm"
	cfg.OCR.RateLimitPerM = 2

	svc := NewService(layout, cfg, repository, &mockOCRProvider{}, fc, nil)
	defer svc.Close()

	srv := api.NewServer(cfg, repository, auth.NewVerifier(cfg.Auth), nil,
		api.WithMediaHandler(svc),
		api.WithOllamaChecker(svc),
	)

	imgBytes := makeTestJPEG(t, 300, 200, 0)

	upload := func() *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, _ := mw.CreateFormFile("file", "voucher.jpg")
		_, _ = part.Write(imgBytes)
		_ = mw.WriteField("role", "front")
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/uploads", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set(api.HeaderRequestedWith, "otokuman")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. First upload -> saved in uploads/tmp/
	rec1 := upload()
	if rec1.Code != http.StatusCreated {
		t.Fatalf("upload1 = %d %s", rec1.Code, rec1.Body.String())
	}
	var up1 struct {
		Image struct {
			ID   int64  `json:"id"`
			Path string `json:"path"`
		} `json:"image"`
		DuplicateWarning string `json:"duplicate_warning"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &up1)
	if !strings.HasPrefix(up1.Image.Path, "uploads/tmp/") || up1.DuplicateWarning != "" {
		t.Fatalf("unexpected upload1: %+v", up1)
	}

	// 2. Start OCR and poll until done
	reqOCR := httptest.NewRequest(http.MethodPost, "/api/uploads/1/ocr", nil)
	reqOCR.Header.Set(api.HeaderRequestedWith, "otokuman")
	recOCR := httptest.NewRecorder()
	srv.ServeHTTP(recOCR, reqOCR)
	if recOCR.Code != http.StatusAccepted {
		t.Fatalf("start OCR = %d %s", recOCR.Code, recOCR.Body.String())
	}
	var job OCRJob
	_ = json.Unmarshal(recOCR.Body.Bytes(), &job)

	var doneJob OCRJob
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rPoll := httptest.NewRequest(http.MethodGet, "/api/ocr/"+job.ID, nil)
		recPoll := httptest.NewRecorder()
		srv.ServeHTTP(recPoll, rPoll)
		_ = json.Unmarshal(recPoll.Body.Bytes(), &doneJob)
		if doneJob.Status == JobDone || doneJob.Status == JobFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if doneJob.Status != JobDone || doneJob.Result == nil || doneJob.Result.Issuer != "モック飲食" || doneJob.Result.ExpiresAt != "2027-03-31" {
		t.Fatalf("unexpected OCR job result: %+v", doneJob)
	}

	// 3. Rate limit check (limit=2 per minute -> 2nd succeeds, 3rd returns 429)
	recOCR2 := httptest.NewRecorder()
	reqOCR2 := httptest.NewRequest(http.MethodPost, "/api/uploads/1/ocr", nil)
	reqOCR2.Header.Set(api.HeaderRequestedWith, "otokuman")
	srv.ServeHTTP(recOCR2, reqOCR2)
	if recOCR2.Code != http.StatusAccepted {
		t.Fatalf("2nd OCR = %d, want 202", recOCR2.Code)
	}
	recOCR3 := httptest.NewRecorder()
	reqOCR3 := httptest.NewRequest(http.MethodPost, "/api/uploads/1/ocr", nil)
	reqOCR3.Header.Set(api.HeaderRequestedWith, "otokuman")
	srv.ServeHTTP(recOCR3, reqOCR3)
	if recOCR3.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd OCR = %d, want 429", recOCR3.Code)
	}

	// 4. Create voucher referencing image 1 -> image moves to uploads/images/
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/vouchers",
		strings.NewReader(`{"issuer":"モック飲食","title":"食事券","kind":"amount","initial_amount":5000,"unit":"円","image_ids":[1]}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set(api.HeaderRequestedWith, "otokuman")
	recCreate := httptest.NewRecorder()
	srv.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create voucher = %d %s", recCreate.Code, recCreate.Body.String())
	}

	imgRec, err := repository.GetImage(context.Background(), 1)
	if err != nil || !strings.HasPrefix(imgRec.Path, "uploads/images/") {
		t.Fatalf("expected committed image under uploads/images/, got %+v err=%v", imgRec, err)
	}

	// 5. Image delivery sets Cache-Control: private, no-store
	recImg := httptest.NewRecorder()
	srv.ServeHTTP(recImg, httptest.NewRequest(http.MethodGet, "/api/images/1", nil))
	if recImg.Code != http.StatusOK || recImg.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("GET /api/images/1 = %d cc=%q", recImg.Code, recImg.Header().Get("Cache-Control"))
	}

	// 6. Second upload of identical image triggers duplicate_warning (still accepted!)
	rec2 := upload()
	if rec2.Code != http.StatusCreated {
		t.Fatalf("upload2 = %d %s", rec2.Code, rec2.Body.String())
	}
	var up2 struct {
		Image struct {
			ID int64 `json:"id"`
		} `json:"image"`
		DuplicateWarning string `json:"duplicate_warning"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &up2)
	if up2.DuplicateWarning == "" {
		t.Fatalf("expected duplicate_warning for identical image, got empty")
	}

	// 7. Advance clock 25 hours and run CleanupExpiredTmp -> draft image 2 deleted, committed image 1 intact
	fc.Advance(25 * time.Hour)
	removed, err := svc.CleanupExpiredTmp(context.Background())
	if err != nil || removed < 1 {
		t.Fatalf("CleanupExpiredTmp = (%d, %v), want >=1", removed, err)
	}
	if _, err := repository.GetImage(context.Background(), up2.Image.ID); err == nil {
		t.Fatal("expected expired draft image to be removed from DB")
	}
	fullCommitted, _ := layout.SafeJoinData(imgRec.Path)
	if _, err := os.Stat(fullCommitted); err != nil {
		t.Fatalf("committed image should remain on disk: %v", err)
	}
}

func TestOCRModelListAndHotSwitch(t *testing.T) {
	tmp := t.TempDir()
	layout := paths.Layout{InstallDir: filepath.Join(tmp, "install"), DataDir: filepath.Join(tmp, "data")}
	if err := layout.EnsureDataDirs(); err != nil {
		t.Fatal(err)
	}

	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{"name": "qwen2.5vl:7b", "size": 6000000000, "details": map[string]any{"parameter_size": "7B", "family": "qwen25vl"}},
					{"name": "qwen2.5vl:3b", "size": 3200000000, "details": map[string]any{"parameter_size": "3B", "family": "qwen25vl"}},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer ollamaSrv.Close()

	cfg := config.Default()
	cfg.Auth.Mode = "none"
	cfg.OCR.Provider = "ollama"
	cfg.OCR.BaseURL = ollamaSrv.URL
	cfg.OCR.Model = ""
	if err := config.Save(layout.ConfigFile(), cfg); err != nil {
		t.Fatal(err)
	}

	database, err := db.Open(layout.DBFile())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	fc := clock.NewFixed(time.Date(2026, 12, 13, 12, 0, 0, 0, clock.JST()))
	if _, _, err := database.Migrate(context.Background(), "", fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	prov, err := ocr.NewProvider(cfg.OCR, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(layout, cfg, repository, prov, fc, nil)
	defer svc.Close()

	srv := api.NewServer(cfg, repository, auth.NewVerifier(cfg.Auth), nil,
		api.WithMediaHandler(svc),
		api.WithOllamaChecker(svc),
	)

	// 1. GET /api/ocr/models lists installed Ollama models and shows ocr_ready=false while model=""
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ocr/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ocr/models = %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		CurrentModel    string          `json:"current_model"`
		OCRReady        bool            `json:"ocr_ready"`
		InstalledModels []ocr.ModelInfo `json:"installed_models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.OCRReady || len(listResp.InstalledModels) != 2 {
		t.Fatalf("unexpected initial models response: %+v", listResp)
	}

	// 2. PUT /api/ocr/model hot-switches to qwen2.5vl:7b, persists to config.yaml, and becomes ready immediately
	reqPut := httptest.NewRequest(http.MethodPut, "/api/ocr/model", strings.NewReader(`{"model":"qwen2.5vl:7b"}`))
	reqPut.Header.Set("Content-Type", "application/json")
	reqPut.Header.Set(api.HeaderRequestedWith, "otokuman")
	recPut := httptest.NewRecorder()
	srv.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/ocr/model = %d %s", recPut.Code, recPut.Body.String())
	}
	if !strings.Contains(recPut.Body.String(), `"ocr_ready":true`) {
		t.Fatalf("expected ocr_ready=true after switching model, got %s", recPut.Body.String())
	}

	// Verify persisted to config.yaml on disk
	reloaded, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil || reloaded.OCR.Model != "qwen2.5vl:7b" {
		t.Fatalf("config.yaml not persisted: model=%q err=%v", reloaded.OCR.Model, err)
	}

	// 3. PUT /api/ocr/model can hot-switch provider to rapidocr + lightweight Ollama text model and persist to config.yaml
	reqRapid := httptest.NewRequest(http.MethodPut, "/api/ocr/model", strings.NewReader(`{"provider":"rapidocr","model":"qwen2.5:3b"}`))
	reqRapid.Header.Set("Content-Type", "application/json")
	reqRapid.Header.Set(api.HeaderRequestedWith, "otokuman")
	recRapid := httptest.NewRecorder()
	srv.ServeHTTP(recRapid, reqRapid)
	if recRapid.Code != http.StatusOK || !strings.Contains(recRapid.Body.String(), `"provider":"rapidocr"`) || !strings.Contains(recRapid.Body.String(), `"model":"qwen2.5:3b"`) {
		t.Fatalf("PUT provider=rapidocr+model failed: %d %s", recRapid.Code, recRapid.Body.String())
	}
	reloaded2, _, err := config.LoadOrInit(layout.ConfigFile())
	if err != nil || reloaded2.OCR.Provider != "rapidocr" || reloaded2.OCR.Model != "qwen2.5:3b" {
		t.Fatalf("config.yaml provider/model not persisted: provider=%q model=%q err=%v", reloaded2.OCR.Provider, reloaded2.OCR.Model, err)
	}
}
