package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"otokuman/internal/auth"
	"otokuman/internal/config"
	"otokuman/internal/domain"
	"otokuman/internal/logging"
	"otokuman/internal/repo"
	"otokuman/internal/version"
)

// OllamaHealthChecker checks whether Ollama and the configured OCR model are ready.
type OllamaHealthChecker interface {
	CheckReady(ctx context.Context) (ready bool, detail string)
}

// MediaHandler handles upload, OCR, and authenticated image serving (Phase 4).
type MediaHandler interface {
	HandleUpload(w http.ResponseWriter, r *http.Request)
	HandleStartOCR(w http.ResponseWriter, r *http.Request)
	HandleGetOCRJob(w http.ResponseWriter, r *http.Request)
	HandleGetImage(w http.ResponseWriter, r *http.Request)
	HandleListOCRModels(w http.ResponseWriter, r *http.Request)
	HandleUpdateOCRModel(w http.ResponseWriter, r *http.Request)
	CurrentModel() string
	CommitImagesForVoucher(ctx context.Context, voucherID int64, imageIDs []int64) error
}

// NotifyHandler handles notification destination listing, test send, and manual retry (Phase 5).
type NotifyHandler interface {
	HandleListDestinations(w http.ResponseWriter, r *http.Request)
	HandleUpdateDestinationURL(w http.ResponseWriter, r *http.Request)
	HandleDeleteDestinationURL(w http.ResponseWriter, r *http.Request)
	HandleTestSend(w http.ResponseWriter, r *http.Request)
	HandleRetry(w http.ResponseWriter, r *http.Request)
	HasFailedNotifications(ctx context.Context) (bool, error)
}

// UpdateHandler handles self-update status, check, and apply endpoints (Phase 7).
type UpdateHandler interface {
	HandleStatus(w http.ResponseWriter, r *http.Request)
	HandleCheck(w http.ResponseWriter, r *http.Request)
	HandleApply(w http.ResponseWriter, r *http.Request)
}

// SecurityHandler handles SSL/TLS certificate settings and built-in Basic password lock endpoints.
type SecurityHandler interface {
	HandleStatus(w http.ResponseWriter, r *http.Request)
	HandleSetPassword(w http.ResponseWriter, r *http.Request)
	HandleDisablePassword(w http.ResponseWriter, r *http.Request)
	HandleUpdateTLS(w http.ResponseWriter, r *http.Request)
	HandleRegenerateSelfSigned(w http.ResponseWriter, r *http.Request)
}

type Server struct {
	cfg            *config.Config
	repo           *repo.Repository
	verifier       *auth.Verifier
	basicLock      *auth.BasicLockManager
	logger         *logging.Logger
	allowedOrigins map[string]struct{}

	ollamaChecker   OllamaHealthChecker
	mediaHandler    MediaHandler
	notifyHandler   NotifyHandler
	updateHandler   UpdateHandler
	securityHandler SecurityHandler
	staticHandler   http.Handler

	maintenance atomic.Bool
	mux         *http.ServeMux
	handler     http.Handler
}

type ServerOption func(*Server)

func WithOllamaChecker(c OllamaHealthChecker) ServerOption {
	return func(s *Server) { s.ollamaChecker = c }
}

func WithMediaHandler(h MediaHandler) ServerOption {
	return func(s *Server) { s.mediaHandler = h }
}

func WithNotifyHandler(h NotifyHandler) ServerOption {
	return func(s *Server) { s.notifyHandler = h }
}

func WithUpdateHandler(h UpdateHandler) ServerOption {
	return func(s *Server) { s.updateHandler = h }
}

func WithStaticHandler(h http.Handler) ServerOption {
	return func(s *Server) { s.staticHandler = h }
}

func WithBasicLock(m *auth.BasicLockManager) ServerOption {
	return func(s *Server) { s.basicLock = m }
}

func WithSecurityHandler(h SecurityHandler) ServerOption {
	return func(s *Server) { s.securityHandler = h }
}

func NewServer(cfg *config.Config, r *repo.Repository, verifier *auth.Verifier, logger *logging.Logger, opts ...ServerOption) *Server {
	s := &Server{
		cfg:      cfg,
		repo:     r,
		verifier: verifier,
		logger:   logger,
		mux:      http.NewServeMux(),
	}
	for _, o := range opts {
		o(s)
	}
	s.allowedOrigins = s.buildAllowedOrigins()
	s.registerRoutes()
	s.handler = s.withSecurityHeaders(s.withAuth(s.withMaintenance(s.withCSRFAndOrigin(s.mux))))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) SetMaintenance(on bool) {
	s.maintenance.Store(on)
}

func (s *Server) IsMaintenance() bool {
	return s.maintenance.Load()
}

func (s *Server) extractJWT(r *http.Request) string {
	return auth.ExtractToken(r)
}

func (s *Server) registerRoutes() {
	// Health endpoints
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)

	// Metadata
	s.mux.HandleFunc("GET /api/meta", s.handleMeta)

	// Vouchers
	s.mux.HandleFunc("GET /api/vouchers", s.handleListVouchers)
	s.mux.HandleFunc("POST /api/vouchers", s.handleCreateVoucher)
	s.mux.HandleFunc("GET /api/vouchers/{id}", s.handleGetVoucher)
	s.mux.HandleFunc("GET /api/vouchers/{id}/barcode", s.handleVoucherBarcode)
	s.mux.HandleFunc("PUT /api/vouchers/{id}", s.handleUpdateVoucher)
	s.mux.HandleFunc("DELETE /api/vouchers/{id}", s.handleDeleteVoucher)

	// Usage & Close/Reopen
	s.mux.HandleFunc("POST /api/vouchers/{id}/usage", s.handleRecordUsage)
	s.mux.HandleFunc("GET /api/usage", s.handleListAllUsage)
	s.mux.HandleFunc("POST /api/usage/{id}/cancel", s.handleCancelUsage)
	s.mux.HandleFunc("POST /api/vouchers/{id}/close", s.handleCloseVoucher)
	s.mux.HandleFunc("POST /api/vouchers/{id}/reopen", s.handleReopenVoucher)

	// Categories
	s.mux.HandleFunc("GET /api/categories", s.handleListCategories)
	s.mux.HandleFunc("POST /api/categories", s.handleCreateCategory)
	s.mux.HandleFunc("PUT /api/categories/{id}", s.handleUpdateCategory)
	s.mux.HandleFunc("DELETE /api/categories/{id}", s.handleDeleteCategory)

	// Media & OCR (Phase 4)
	s.mux.HandleFunc("POST /api/uploads", s.wrapMedia(func(h MediaHandler, w http.ResponseWriter, r *http.Request) { h.HandleUpload(w, r) }))
	s.mux.HandleFunc("POST /api/uploads/{id}/ocr", s.wrapMedia(func(h MediaHandler, w http.ResponseWriter, r *http.Request) { h.HandleStartOCR(w, r) }))
	s.mux.HandleFunc("GET /api/ocr/models", s.wrapMedia(func(h MediaHandler, w http.ResponseWriter, r *http.Request) { h.HandleListOCRModels(w, r) }))
	s.mux.HandleFunc("PUT /api/ocr/model", s.wrapMedia(func(h MediaHandler, w http.ResponseWriter, r *http.Request) { h.HandleUpdateOCRModel(w, r) }))
	s.mux.HandleFunc("GET /api/ocr/{job_id}", s.wrapMedia(func(h MediaHandler, w http.ResponseWriter, r *http.Request) { h.HandleGetOCRJob(w, r) }))
	s.mux.HandleFunc("GET /api/images/{id}", s.wrapMedia(func(h MediaHandler, w http.ResponseWriter, r *http.Request) { h.HandleGetImage(w, r) }))

	// Notifications (Phase 5)
	s.mux.HandleFunc("GET /api/notify/destinations", s.wrapNotify(func(h NotifyHandler, w http.ResponseWriter, r *http.Request) { h.HandleListDestinations(w, r) }))
	s.mux.HandleFunc("PUT /api/notify/destinations/{id}/url", s.wrapNotify(func(h NotifyHandler, w http.ResponseWriter, r *http.Request) { h.HandleUpdateDestinationURL(w, r) }))
	s.mux.HandleFunc("DELETE /api/notify/destinations/{id}/url", s.wrapNotify(func(h NotifyHandler, w http.ResponseWriter, r *http.Request) { h.HandleDeleteDestinationURL(w, r) }))
	s.mux.HandleFunc("POST /api/notify/test", s.wrapNotify(func(h NotifyHandler, w http.ResponseWriter, r *http.Request) { h.HandleTestSend(w, r) }))
	s.mux.HandleFunc("POST /api/notify/retry", s.wrapNotify(func(h NotifyHandler, w http.ResponseWriter, r *http.Request) { h.HandleRetry(w, r) }))

	// Self-update (Phase 7)
	s.mux.HandleFunc("GET /api/update/status", s.wrapUpdate(func(h UpdateHandler, w http.ResponseWriter, r *http.Request) { h.HandleStatus(w, r) }))
	s.mux.HandleFunc("POST /api/update/check", s.wrapUpdate(func(h UpdateHandler, w http.ResponseWriter, r *http.Request) { h.HandleCheck(w, r) }))
	s.mux.HandleFunc("POST /api/update/apply", s.wrapUpdate(func(h UpdateHandler, w http.ResponseWriter, r *http.Request) { h.HandleApply(w, r) }))

	// Security settings (SSL/TLS + built-in Basic password lock)
	s.mux.HandleFunc("GET /api/security/status", s.wrapSecurity(func(h SecurityHandler, w http.ResponseWriter, r *http.Request) { h.HandleStatus(w, r) }))
	s.mux.HandleFunc("PUT /api/security/password", s.wrapSecurity(func(h SecurityHandler, w http.ResponseWriter, r *http.Request) { h.HandleSetPassword(w, r) }))
	s.mux.HandleFunc("DELETE /api/security/password", s.wrapSecurity(func(h SecurityHandler, w http.ResponseWriter, r *http.Request) { h.HandleDisablePassword(w, r) }))
	s.mux.HandleFunc("PUT /api/security/tls", s.wrapSecurity(func(h SecurityHandler, w http.ResponseWriter, r *http.Request) { h.HandleUpdateTLS(w, r) }))
	s.mux.HandleFunc("POST /api/security/tls/regenerate", s.wrapSecurity(func(h SecurityHandler, w http.ResponseWriter, r *http.Request) { h.HandleRegenerateSelfSigned(w, r) }))

	// Static/PWA UI (Phase 6) — explicitly block any accidental /uploads/ static path
	s.mux.HandleFunc("/uploads/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "リソースが見つかりません。")
	})
	if s.staticHandler != nil {
		s.mux.Handle("/", s.staticHandler)
	}
}

func (s *Server) wrapMedia(fn func(MediaHandler, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.mediaHandler == nil {
			writeError(w, http.StatusNotImplemented, "画像・OCR 機能は現在利用できません。")
			return
		}
		fn(s.mediaHandler, w, r)
	}
}

func (s *Server) wrapNotify(fn func(NotifyHandler, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.notifyHandler == nil {
			writeError(w, http.StatusNotImplemented, "通知機能は現在利用できません。")
			return
		}
		fn(s.notifyHandler, w, r)
	}
}

func (s *Server) wrapUpdate(fn func(UpdateHandler, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.updateHandler == nil {
			writeError(w, http.StatusNotImplemented, "アップデート機能は現在利用できません。")
			return
		}
		fn(s.updateHandler, w, r)
	}
}

func (s *Server) wrapSecurity(fn func(SecurityHandler, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.securityHandler == nil {
			writeError(w, http.StatusNotImplemented, "セキュリティ設定機能は現在利用できません。")
			return
		}
		fn(s.securityHandler, w, r)
	}
}

// GET /healthz — liveness (DB only; never fails because of Ollama, per spec section 10).
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if err := s.repo.DB().Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "error",
			"db":     "ng",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"db":          "ok",
		"maintenance": s.IsMaintenance(),
		"version":     version.Version,
	})
}

// GET /readyz — readiness (DB + optional Ollama status).
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	dbOK := s.repo.DB().Ping(r.Context()) == nil
	ocrReady := false
	ocrDetail := "未設定"
	if s.ollamaChecker != nil {
		ocrReady, ocrDetail = s.ollamaChecker.CheckReady(r.Context())
	}
	status := http.StatusOK
	overall := "ready"
	if !dbOK {
		status = http.StatusServiceUnavailable
		overall = "not_ready"
	} else if !ocrReady {
		overall = "degraded"
	}
	writeJSON(w, status, map[string]any{
		"status":      overall,
		"db":          dbOK,
		"ocr_ready":   ocrReady,
		"ocr_detail":  ocrDetail,
		"maintenance": s.IsMaintenance(),
	})
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	ocrReady := false
	ocrDetail := "OCR 未構成"
	if s.ollamaChecker != nil {
		ocrReady, ocrDetail = s.ollamaChecker.CheckReady(r.Context())
	}
	hasNotifyFail := false
	if s.notifyHandler != nil {
		if failed, err := s.notifyHandler.HasFailedNotifications(r.Context()); err == nil {
			hasNotifyFail = failed
		}
	}
	ocrModel := s.cfg.OCR.Model
	if s.mediaHandler != nil {
		ocrModel = s.mediaHandler.CurrentModel()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":                  version.Version,
		"commit":                   version.Commit,
		"ocr_ready":                ocrReady,
		"ocr_detail":               ocrDetail,
		"ocr_model":                ocrModel,
		"notify_enabled":           s.cfg.Notify.Enabled,
		"notify_time":              s.cfg.Notify.Time,
		"notify_days_before":       s.cfg.Notify.DaysBefore,
		"has_failed_notifications": hasNotifyFail,
		"update_auto_apply":        s.cfg.Update.AutoApply,
		"update_apply_time":        s.cfg.Update.ApplyTime,
		"update_channel":           s.cfg.Update.Channel,
		"maintenance":              s.IsMaintenance(),
	})
}

func (s *Server) handleListVouchers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := repo.ListVouchersFilter{
		Status: q.Get("status"),
		Query:  q.Get("q"),
		Sort:   q.Get("sort"),
	}
	if catStr := strings.TrimSpace(q.Get("category")); catStr != "" {
		id, err := strconv.ParseInt(catStr, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "category パラメータは整数で指定してください。")
			return
		}
		filter.CategoryID = &id
	}
	if expStr := strings.TrimSpace(q.Get("expiring_within")); expStr != "" {
		days, err := strconv.Atoi(expStr)
		if err != nil || days < 0 {
			writeError(w, http.StatusBadRequest, "expiring_within は 0 以上の整数で指定してください。")
			return
		}
		filter.ExpiringWithin = &days
	}

	items, counts, err := s.repo.ListVouchersWithCounts(r.Context(), filter)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if items == nil {
		items = []domain.Voucher{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"vouchers":      items,
		"status_counts": counts,
	})
}

func (s *Server) handleCreateVoucher(w http.ResponseWriter, r *http.Request) {
	var in repo.CreateVoucherInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := s.repo.CreateVoucher(r.Context(), in)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if len(in.ImageIDs) > 0 && s.mediaHandler != nil {
		if err := s.mediaHandler.CommitImagesForVoucher(r.Context(), v.ID, in.ImageIDs); err != nil {
			if s.logger != nil {
				s.logger.Warn("media", "画像の確定紐付けに失敗しました", map[string]any{"voucher_id": v.ID, "error": err.Error()})
			}
		}
	}
	imgs, _ := s.repo.ListVoucherImages(r.Context(), v.ID)
	if imgs == nil {
		imgs = []domain.VoucherImage{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"voucher": v,
		"images":  imgs,
	})
}

func (s *Server) handleGetVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	v, err := s.repo.GetVoucher(r.Context(), id)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	logs, err := s.repo.ListUsageLogs(r.Context(), &id, 200)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if logs == nil {
		logs = []domain.UsageLog{}
	}
	imgs, err := s.repo.ListVoucherImages(r.Context(), id)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if imgs == nil {
		imgs = []domain.VoucherImage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"voucher":    v,
		"usage_logs": logs,
		"images":     imgs,
	})
}

func (s *Server) handleUpdateVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	var in repo.UpdateVoucherInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := s.repo.UpdateVoucher(r.Context(), id, in)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"voucher": v})
}

func (s *Server) handleDeleteVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	if err := s.repo.SoftDeleteVoucher(r.Context(), id); err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleRecordUsage(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	var in repo.RecordUsageInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	entry, v, err := s.repo.RecordUsage(r.Context(), id, in)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"usage":   entry,
		"voucher": v,
	})
}

func (s *Server) handleListAllUsage(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if ls := strings.TrimSpace(r.URL.Query().Get("limit")); ls != "" {
		if n, err := strconv.Atoi(ls); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	logs, err := s.repo.ListUsageLogs(r.Context(), nil, limit)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if logs == nil {
		logs = []domain.UsageLog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage_logs": logs})
}

func (s *Server) handleCancelUsage(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "履歴 ID の形式が不正です。")
		return
	}
	var body struct {
		Note string `json:"note"`
	}
	// Body is optional for cancel
	_ = decodeJSONAllowEmpty(r, &body)
	entry, v, err := s.repo.CancelUsage(r.Context(), id, body.Note)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"usage":   entry,
		"voucher": v,
	})
}

func (s *Server) handleCloseVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	var body struct {
		Reason domain.CloseReason `json:"reason"`
	}
	if err := decodeJSONAllowEmpty(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := s.repo.CloseVoucher(r.Context(), id, body.Reason)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"voucher": v})
}

func (s *Server) handleReopenVoucher(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "ID の形式が不正です。")
		return
	}
	v, err := s.repo.ReopenVoucher(r.Context(), id)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"voucher": v})
}

func (s *Server) handleListCategories(w http.ResponseWriter, r *http.Request) {
	cats, err := s.repo.ListCategories(r.Context())
	if err != nil {
		writeRepoError(w, err)
		return
	}
	if cats == nil {
		cats = []domain.Category{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"categories": cats})
}

func (s *Server) handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		SortOrder int    `json:"sort_order"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cat, err := s.repo.CreateCategory(r.Context(), body.Name, body.SortOrder)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"category": cat})
}

func (s *Server) handleUpdateCategory(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "カテゴリ ID の形式が不正です。")
		return
	}
	var body struct {
		Name      string `json:"name"`
		SortOrder int    `json:"sort_order"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cat, err := s.repo.UpdateCategory(r.Context(), id, body.Name, body.SortOrder)
	if err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"category": cat})
}

func (s *Server) handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "カテゴリ ID の形式が不正です。")
		return
	}
	if err := s.repo.DeleteCategory(r.Context(), id); err != nil {
		writeRepoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func parseID(s string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
}

func decodeJSON(r *http.Request, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return errors.New("リクエスト本文の読み込みに失敗しました。")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return errors.New("リクエスト本文が空です。")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("JSON の形式が不正です。")
	}
	return nil
}

func decodeJSONAllowEmpty(r *http.Request, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return errors.New("リクエスト本文の読み込みに失敗しました。")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("JSON の形式が不正です。")
	}
	return nil
}

func writeRepoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrValidation),
		errors.Is(err, domain.ErrInsufficientFunds),
		errors.Is(err, domain.ErrAlreadyCanceled),
		errors.Is(err, domain.ErrInvalidCancel),
		errors.Is(err, domain.ErrOverflow),
		errors.Is(err, domain.ErrVoucherClosed),
		errors.Is(err, domain.ErrVoucherDeleted):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "サーバ内部エラーが発生しました。")
	}
}
