package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/domain"
	"otokuman/internal/logging"
	"otokuman/internal/ocr"
	"otokuman/internal/paths"
	"otokuman/internal/repo"
)

type OCRJobStatus string

const (
	JobPending OCRJobStatus = "pending"
	JobRunning OCRJobStatus = "running"
	JobDone    OCRJobStatus = "done"
	JobFailed  OCRJobStatus = "failed"
)

type OCRJob struct {
	ID        string                `json:"job_id"`
	ImageID   int64                 `json:"image_id"`
	Status    OCRJobStatus          `json:"status"`
	Result    *ocr.NormalizedResult `json:"result,omitempty"`
	Error     string                `json:"error,omitempty"`
	Model     string                `json:"model,omitempty"`
	CreatedAt string                `json:"created_at"`
	UpdatedAt string                `json:"updated_at"`
}

// Service manages image uploads, tmp cleanup, authenticated image serving, and serialized OCR jobs.
type Service struct {
	layout   paths.Layout
	cfg      *config.Config
	repo     *repo.Repository
	provider ocr.Provider
	clk      clock.Clock
	logger   *logging.Logger

	// Serialized OCR queue (concurrency = 1, spec section 7.6 & 9)
	jobQueue  chan string
	stopCh    chan struct{}
	stopOnce  sync.Once
	wg        sync.WaitGroup
	activeOCR atomic.Int32

	mu         sync.RWMutex
	jobs       map[string]*OCRJob
	rateWindow []time.Time
}

func NewService(layout paths.Layout, cfg *config.Config, r *repo.Repository, provider ocr.Provider, clk clock.Clock, logger *logging.Logger) *Service {
	if clk == nil {
		clk = clock.NewReal()
	}
	s := &Service{
		layout:   layout,
		cfg:      cfg,
		repo:     r,
		provider: provider,
		clk:      clk,
		logger:   logger,
		jobQueue: make(chan string, 32),
		stopCh:   make(chan struct{}),
		jobs:     make(map[string]*OCRJob),
	}
	s.wg.Add(1)
	go s.ocrWorker()
	return s
}

func (s *Service) Close() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	s.wg.Wait()
}

func (s *Service) ActiveOCRCount() int {
	return int(s.activeOCR.Load())
}

func (s *Service) getProvider() ocr.Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.provider
}

func (s *Service) CheckReady(ctx context.Context) (bool, string) {
	prov := s.getProvider()
	if prov == nil {
		return false, "OCR プロバイダが未設定です"
	}
	return prov.CheckReady(ctx)
}

func (s *Service) CurrentModel() string {
	prov := s.getProvider()
	if mm, ok := prov.(ocr.ModelManager); ok {
		return mm.GetModel()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.OCR.Model
}

// HandleListOCRModels handles GET /api/ocr/models.
func (s *Service) HandleListOCRModels(w http.ResponseWriter, r *http.Request) {
	ready, detail := s.CheckReady(r.Context())
	s.mu.RLock()
	curProvider := s.cfg.OCR.Provider
	curModel := s.cfg.OCR.Model
	ocrCfgCopy := s.cfg.OCR
	s.mu.RUnlock()

	var installed []ocr.ModelInfo
	listErr := ""
	// Query Ollama installed models so user can select either a text-analysis LLM (for RapidOCR hybrid) or a VLM (for Ollama)
	if ocrCfgCopy.Provider == "ollama" || ocrCfgCopy.Provider == "openai_compat" {
		if mm, ok := s.getProvider().(ocr.ModelManager); ok {
			list, err := mm.ListModels(r.Context())
			if err != nil {
				listErr = err.Error()
			} else {
				installed = list
			}
		}
	} else {
		olCfg := ocrCfgCopy
		olCfg.Provider = "ollama"
		if olCfg.BaseURL == "" {
			olCfg.BaseURL = "http://127.0.0.1:11434"
		}
		if olProv, err := ocr.NewProvider(olCfg, nil); err == nil {
			if mm, ok := olProv.(ocr.ModelManager); ok {
				if list, lerr := mm.ListModels(r.Context()); lerr == nil {
					installed = list
				}
			}
		}
	}
	if installed == nil {
		installed = []ocr.ModelInfo{}
	}

	rapidReady, rapidDetail := ocr.NewRapidOCRProvider(ocrCfgCopy, nil).CheckReady(r.Context())
	recommended := []map[string]string{
		{"name": "qwen2.5:3b", "note": "【RapidOCR併用・推奨】軽量テキスト分析モデル (約1.9GB / 1〜3秒で社名・金額・ポイントを分類)"},
		{"name": "qwen2.5:1.5b", "note": "【RapidOCR併用・超軽量】省メモリ向けテキスト分析モデル (約1.0GB)"},
		{"name": "qwen2.5vl:3b", "note": "【Ollama単独VLM】軽量・速度と精度のバランス重視 (RAM 12GB以上)"},
		{"name": "qwen2.5vl:7b", "note": "【Ollama単独VLM】高精度・日本語優待券向け (RAM 24GB以上 / VRAM 8GB以上)"},
	}
	writeMediaJSON(w, http.StatusOK, map[string]any{
		"provider":           curProvider,
		"current_model":      curModel,
		"ocr_ready":          ready,
		"ocr_detail":         detail,
		"rapidocr_ready":     rapidReady,
		"rapidocr_detail":    rapidDetail,
		"ollama_error":       listErr,
		"installed_models":   installed,
		"recommended_models": recommended,
	})
}

// HandleUpdateOCRModel handles PUT /api/ocr/model (persists provider/model to config.yaml and hot-reloads active OCR provider).
func (s *Service) HandleUpdateOCRModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string  `json:"provider"`
		Model    *string `json:"model"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil || json.Unmarshal(raw, &body) != nil {
		writeMediaError(w, http.StatusBadRequest, "リクエスト形式が不正です。")
		return
	}
	reqProvider := strings.TrimSpace(body.Provider)
	if reqProvider != "" && reqProvider != "rapidocr" && reqProvider != "ollama" && reqProvider != "openai_compat" {
		writeMediaError(w, http.StatusBadRequest, "OCR エンジンは rapidocr / ollama / openai_compat のいずれかを指定してください。")
		return
	}
	var modelProvided bool
	var model string
	if body.Model != nil {
		modelProvided = true
		model = strings.TrimSpace(*body.Model)
		if strings.ContainsAny(model, " \t\r\n") || len(model) > 128 {
			writeMediaError(w, http.StatusBadRequest, "モデル名の形式が不正です。")
			return
		}
	}

	// Update config in memory and persist to config.yaml atomically
	s.mu.Lock()
	prevModel := s.cfg.OCR.Model
	prevProvider := s.cfg.OCR.Provider
	if reqProvider != "" {
		s.cfg.OCR.Provider = reqProvider
	}
	if modelProvided {
		s.cfg.OCR.Model = model
	}
	cfgCopy := *s.cfg
	s.mu.Unlock()

	if err := config.Save(s.layout.ConfigFile(), &cfgCopy); err != nil {
		s.mu.Lock()
		s.cfg.OCR.Model = prevModel
		s.cfg.OCR.Provider = prevProvider
		s.mu.Unlock()
		writeMediaError(w, http.StatusInternalServerError, fmt.Sprintf("設定ファイルへの保存に失敗しました: %s", err.Error()))
		return
	}

	if reqProvider != "" && reqProvider != prevProvider {
		if newProv, perr := ocr.NewProvider(cfgCopy.OCR, nil); perr == nil {
			s.mu.Lock()
			s.provider = newProv
			s.mu.Unlock()
		}
	} else if mm, ok := s.getProvider().(ocr.ModelManager); ok && modelProvided {
		mm.SetModel(cfgCopy.OCR.Model)
	}

	ready, detail := s.CheckReady(r.Context())
	if s.logger != nil {
		s.logger.Audit("ocr", "OCR 設定を変更しました", map[string]any{
			"provider":  cfgCopy.OCR.Provider,
			"model":     cfgCopy.OCR.Model,
			"ocr_ready": ready,
		})
	}
	writeMediaJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"provider":   cfgCopy.OCR.Provider,
		"model":      cfgCopy.OCR.Model,
		"ocr_ready":  ready,
		"ocr_detail": detail,
	})
}

// HandleUpload handles POST /api/uploads (multipart/form-data with field "file" and optional "role").
func (s *Service) HandleUpload(w http.ResponseWriter, r *http.Request) {
	maxBytes := s.cfg.Upload.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 10 * 1024 * 1024
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+1024*64)

	if err := r.ParseMultipartForm(maxBytes + 1024*64); err != nil {
		writeMediaError(w, http.StatusBadRequest, "アップロードサイズの上限（10MB）を超えているか、形式が不正です。")
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeMediaError(w, http.StatusBadRequest, "画像ファイル (file) を指定してください。")
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		writeMediaError(w, http.StatusBadRequest, "画像の読み込みに失敗しました。")
		return
	}
	if int64(len(raw)) > maxBytes {
		writeMediaError(w, http.StatusRequestEntityTooLarge, "ファイルサイズが上限（10MB）を超えています。")
		return
	}

	processed, err := ProcessImage(raw, maxBytes, s.cfg.Upload.MaxPixels, s.cfg.OCR.MaxImagePx)
	if err != nil {
		writeMediaError(w, http.StatusBadRequest, err.Error())
		return
	}

	role := domain.ImageRole(strings.TrimSpace(r.FormValue("role")))
	if !role.Valid() {
		role = domain.RoleFront
	}

	if err := os.MkdirAll(s.layout.TmpDir(), 0o700); err != nil {
		writeMediaError(w, http.StatusInternalServerError, "一時保存ディレクトリの準備に失敗しました。")
		return
	}

	filename := uuid.NewString() + ".jpg"
	relPath := filepath.ToSlash(filepath.Join("uploads", "tmp", filename))
	fullPath, err := s.layout.SafeJoinData(relPath)
	if err != nil {
		writeMediaError(w, http.StatusInternalServerError, "保存パスの解決に失敗しました。")
		return
	}
	if err := os.WriteFile(fullPath, processed.JPEGBytes, 0o600); err != nil {
		writeMediaError(w, http.StatusInternalServerError, "画像の保存に失敗しました。")
		return
	}

	// Duplicate detection by SHA-256 (warn, never reject per spec 6.1)
	dups, _ := s.repo.FindImagesBySHA256(r.Context(), processed.SHA256)
	dupVoucherIDs := make([]int64, 0, len(dups))
	for _, d := range dups {
		if d.VoucherID != nil {
			dupVoucherIDs = append(dupVoucherIDs, *d.VoucherID)
		}
	}

	imgRec, err := s.repo.InsertImage(r.Context(), domain.VoucherImage{
		Path:      relPath,
		Role:      role,
		SHA256:    processed.SHA256,
		CreatedAt: s.clk.NowRFC3339(),
	})
	if err != nil {
		_ = os.Remove(fullPath)
		writeMediaError(w, http.StatusInternalServerError, "画像メタデータの保存に失敗しました。")
		return
	}

	warning := ""
	if len(dupVoucherIDs) > 0 {
		warning = "同じ画像がすでに登録済みの可能性があります。内容をご確認ください。"
	}

	writeMediaJSON(w, http.StatusCreated, map[string]any{
		"image":                 imgRec,
		"width":                 processed.Width,
		"height":                processed.Height,
		"duplicate_warning":     warning,
		"duplicate_voucher_ids": dupVoucherIDs,
	})
}

// HandleGetImage handles GET /api/images/{id} (authenticated, no-store).
func (s *Service) HandleGetImage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil {
		writeMediaError(w, http.StatusBadRequest, "画像 ID が不正です。")
		return
	}
	imgRec, err := s.repo.GetImage(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeMediaError(w, http.StatusNotFound, "画像が見つかりません。")
			return
		}
		writeMediaError(w, http.StatusInternalServerError, "画像情報の取得に失敗しました。")
		return
	}

	fullPath, err := s.layout.SafeJoinData(imgRec.Path)
	if err != nil {
		writeMediaError(w, http.StatusForbidden, "不正な画像パスです。")
		return
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		writeMediaError(w, http.StatusNotFound, "画像ファイルが見つかりません。")
		return
	}

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// CommitImagesForVoucher moves uploaded draft images from uploads/tmp/ to uploads/images/ and links them.
func (s *Service) CommitImagesForVoucher(ctx context.Context, voucherID int64, imageIDs []int64) error {
	if err := os.MkdirAll(s.layout.ImagesDir(), 0o700); err != nil {
		return err
	}
	for _, imgID := range imageIDs {
		imgRec, err := s.repo.GetImage(ctx, imgID)
		if err != nil {
			return err
		}
		if imgRec.VoucherID != nil && *imgRec.VoucherID == voucherID {
			continue
		}
		oldFull, err := s.layout.SafeJoinData(imgRec.Path)
		if err != nil {
			return err
		}
		base := filepath.Base(oldFull)
		newRel := filepath.ToSlash(filepath.Join("uploads", "images", base))
		newFull, err := s.layout.SafeJoinData(newRel)
		if err != nil {
			return err
		}
		if oldFull != newFull {
			if err := moveFile(oldFull, newFull); err != nil {
				return fmt.Errorf("画像の確定移動に失敗しました: %w", err)
			}
		}
		if err := s.repo.AttachImageToVoucher(ctx, imgID, voucherID, newRel, imgRec.Role); err != nil {
			return err
		}
	}
	return nil
}

// CleanupExpiredTmp removes uncommitted draft images older than tmp_ttl_hours (default 24h).
func (s *Service) CleanupExpiredTmp(ctx context.Context) (int, error) {
	ttlHours := s.cfg.Upload.TmpTTLHours
	if ttlHours <= 0 {
		ttlHours = 24
	}
	cutoff := s.clk.Now().Add(-time.Duration(ttlHours) * time.Hour)
	cutoffStr := cutoff.Format(time.RFC3339)

	removed := 0
	dbPaths, err := s.repo.DeleteExpiredDraftImages(ctx, cutoffStr)
	if err != nil {
		return 0, err
	}
	for _, rel := range dbPaths {
		if full, err := s.layout.SafeJoinData(rel); err == nil {
			if os.Remove(full) == nil {
				removed++
			}
		}
	}

	// Also clean orphan files inside uploads/tmp/ older than TTL
	entries, err := os.ReadDir(s.layout.TmpDir())
	if err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			info, err := ent.Info()
			if err != nil {
				continue
			}
			if info.ModTime().Before(cutoff) {
				if os.Remove(filepath.Join(s.layout.TmpDir(), ent.Name())) == nil {
					removed++
				}
			}
		}
	}
	return removed, nil
}

// HandleStartOCR handles POST /api/uploads/{id}/ocr (rate-limited, queued concurrency=1).
func (s *Service) HandleStartOCR(w http.ResponseWriter, r *http.Request) {
	imgID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil {
		writeMediaError(w, http.StatusBadRequest, "画像 ID が不正です。")
		return
	}
	if _, err := s.repo.GetImage(r.Context(), imgID); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeMediaError(w, http.StatusNotFound, "対象の画像が見つかりません。")
			return
		}
		writeMediaError(w, http.StatusInternalServerError, "画像情報の取得に失敗しました。")
		return
	}

	if !s.allowRateLimit() {
		writeMediaError(w, http.StatusTooManyRequests, "OCR の実行回数上限に達しました。1分ほど待ってから再試行してください。")
		return
	}

	nowStr := s.clk.NowRFC3339()
	job := &OCRJob{
		ID:        uuid.NewString(),
		ImageID:   imgID,
		Status:    JobPending,
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
	}

	jobSnapshot := *job
	s.mu.Lock()
	s.jobs[job.ID] = job
	s.mu.Unlock()

	select {
	case s.jobQueue <- job.ID:
	default:
		s.mu.Lock()
		job.Status = JobFailed
		job.Error = "OCR キューが混雑しています。しばらく待ってから再試行するか手動入力をご利用ください。"
		errMsg := job.Error
		s.mu.Unlock()
		writeMediaError(w, http.StatusTooManyRequests, errMsg)
		return
	}

	writeMediaJSON(w, http.StatusAccepted, jobSnapshot)
}

// HandleGetOCRJob handles GET /api/ocr/{job_id}.
func (s *Service) HandleGetOCRJob(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.PathValue("job_id"))
	s.mu.RLock()
	job, ok := s.jobs[jobID]
	var copyJob OCRJob
	if ok {
		copyJob = *job
	}
	s.mu.RUnlock()

	if !ok {
		writeMediaError(w, http.StatusNotFound, "OCR ジョブが見つかりません。")
		return
	}
	writeMediaJSON(w, http.StatusOK, copyJob)
}

func (s *Service) allowRateLimit() bool {
	limit := s.cfg.OCR.RateLimitPerM
	if limit <= 0 {
		limit = 10
	}
	now := s.clk.Now()
	cutoff := now.Add(-1 * time.Minute)

	s.mu.Lock()
	defer s.mu.Unlock()

	kept := s.rateWindow[:0]
	for _, ts := range s.rateWindow {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		s.rateWindow = kept
		return false
	}
	s.rateWindow = append(kept, now)
	return true
}

func (s *Service) ocrWorker() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stopCh:
			return
		case jobID := <-s.jobQueue:
			s.processOCRJob(jobID)
		}
	}
}

func (s *Service) processOCRJob(jobID string) {
	s.activeOCR.Add(1)
	defer s.activeOCR.Add(-1)

	s.mu.Lock()
	job, ok := s.jobs[jobID]
	if !ok {
		s.mu.Unlock()
		return
	}
	job.Status = JobRunning
	job.UpdatedAt = s.clk.NowRFC3339()
	imgID := job.ImageID
	s.mu.Unlock()

	timeout := time.Duration(s.cfg.OCR.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	imgRec, err := s.repo.GetImage(ctx, imgID)
	if err != nil {
		s.finishJob(jobID, JobFailed, nil, "", "画像情報の取得に失敗しました。手動入力をご利用ください。")
		return
	}
	fullPath, err := s.layout.SafeJoinData(imgRec.Path)
	if err != nil {
		s.finishJob(jobID, JobFailed, nil, "", "画像パスが不正です。")
		return
	}
	imgBytes, err := os.ReadFile(fullPath)
	if err != nil {
		s.finishJob(jobID, JobFailed, nil, "", "画像ファイルを読み込めませんでした。")
		return
	}

	// Step 1: Pure-Go barcode/QR scan (priority over VLM)
	barcodeRes := ocr.ScanBarcode(imgBytes)

	// Load valid categories
	cats, _ := s.repo.ListCategories(ctx)
	catNames := make([]string, 0, len(cats))
	for _, c := range cats {
		catNames = append(catNames, c.Name)
	}

	// Step 2: Local OCR call (RapidOCR / Ollama VLM; graceful fallback to manual input if unavailable or fails)
	var raw *ocr.RawExtraction
	var modelUsed string
	var ocrErr error
	prov := s.getProvider()
	if prov != nil && s.CurrentModel() != "" {
		raw, modelUsed, ocrErr = prov.Extract(ctx, imgBytes, catNames)
	} else {
		ocrErr = errors.New("OCR エンジンまたはモデルが未設定・利用不可です")
	}

	normalized := ocr.ValidateAndNormalize(raw, barcodeRes, catNames, s.clk.Today())

	if ocrErr != nil {
		normalized.FallbackManual = true
		normalized.Warnings = append(normalized.Warnings, "自動読み取りに失敗したため、手動入力に切り替えてください。")
		if s.logger != nil {
			s.logger.Warn("ocr", "OCR 処理に失敗しました（手動入力フォールバック）", map[string]any{
				"image_id": imgID,
				"error":    ocrErr.Error(),
			})
		}
		// Still return done with barcode result & fallback_manual=true so UI immediately populates what we have
		s.finishJob(jobID, JobDone, &normalized, modelUsed, ocrErr.Error())
		return
	}

	// Persist sanitized structured JSON (omitting raw_text by default per spec 7.6)
	persisted := ocr.MarshalPersistedJSON(raw, s.cfg.OCR.SaveRawText)
	if persisted != "" {
		_ = s.repo.UpdateImageOCR(ctx, imgID, persisted, modelUsed)
	}

	s.finishJob(jobID, JobDone, &normalized, modelUsed, "")
}

func (s *Service) finishJob(jobID string, status OCRJobStatus, res *ocr.NormalizedResult, model, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job, ok := s.jobs[jobID]; ok {
		job.Status = status
		job.Result = res
		job.Model = model
		job.Error = errMsg
		job.UpdatedAt = s.clk.NowRFC3339()
	}
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Fallback cross-device copy + remove
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}

func writeMediaJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeMediaError(w http.ResponseWriter, status int, msg string) {
	writeMediaJSON(w, status, map[string]any{"error": msg})
}
