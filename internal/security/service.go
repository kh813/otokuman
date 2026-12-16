package security

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"otokuman/internal/auth"
	"otokuman/internal/config"
	"otokuman/internal/logging"
	"otokuman/internal/paths"
	"otokuman/internal/tlsutil"
)

// Service handles Web UI security settings (SSL/TLS configuration & built-in Basic password lock).
type Service struct {
	layout    paths.Layout
	cfg       *config.Config
	basicLock *auth.BasicLockManager
	logger    *logging.Logger
	mu        sync.Mutex
}

func NewService(layout paths.Layout, cfg *config.Config, basicLock *auth.BasicLockManager, logger *logging.Logger) *Service {
	return &Service{
		layout:    layout,
		cfg:       cfg,
		basicLock: basicLock,
		logger:    logger,
	}
}

func (s *Service) HandleStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	tlsCfg := s.cfg.Server.TLS
	authMode := s.cfg.Auth.Mode
	s.mu.Unlock()

	certInfo, err := tlsutil.Inspect(s.layout, tlsCfg)
	certErr := ""
	if err != nil {
		certErr = err.Error()
	}

	writeSecJSON(w, http.StatusOK, map[string]any{
		"auth_mode":    authMode,
		"basic_lock":   s.basicLock.Status(),
		"tls":          certInfo,
		"tls_error":    certErr,
		"tls_cert_cfg": tlsCfg.CertFile,
		"tls_key_cfg":  tlsCfg.KeyFile,
	})
}

func (s *Service) HandleSetPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeSecJSON(r, &body); err != nil {
		writeSecError(w, http.StatusBadRequest, "リクエスト形式が不正です。")
		return
	}
	st, err := s.basicLock.SetPassword(r.Context(), body.Username, body.Password)
	if err != nil {
		writeSecError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.logger != nil {
		s.logger.Info("security", "パスワードロック (Basic 認証) を有効化・更新しました", map[string]any{
			"username": st.Username,
		})
	}
	writeSecJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"basic_lock": st,
		"message":    "パスワードロックを保存し即時有効化しました。次回アクセス時から Basic 認証が求められます。",
	})
}

func (s *Service) HandleDisablePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentPassword string `json:"current_password"`
	}
	_ = decodeSecJSON(r, &body)
	st, err := s.basicLock.Disable(r.Context(), body.CurrentPassword, false)
	if err != nil {
		writeSecError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.logger != nil {
		s.logger.Info("security", "パスワードロック (Basic 認証) を解除しました", nil)
	}
	writeSecJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"basic_lock": st,
		"message":    "パスワードロックを解除しました。",
	})
}

func (s *Service) HandleUpdateTLS(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled  bool   `json:"enabled"`
		CertFile string `json:"cert_file"`
		KeyFile  string `json:"key_file"`
	}
	if err := decodeSecJSON(r, &body); err != nil {
		writeSecError(w, http.StatusBadRequest, "リクエスト形式が不正です。")
		return
	}

	newTLS := config.TLSConfig{
		Enabled:  body.Enabled,
		CertFile: strings.TrimSpace(body.CertFile),
		KeyFile:  strings.TrimSpace(body.KeyFile),
	}
	if (newTLS.CertFile == "") != (newTLS.KeyFile == "") {
		writeSecError(w, http.StatusBadRequest, "カスタム証明書を使う場合は証明書ファイル (cert_file) と秘密鍵ファイル (key_file) の両方を指定してください。自己署名証明書を自動生成する場合は両方空欄にしてください。")
		return
	}

	// Pre-validate custom certificate or pre-generate self-signed certificate BEFORE saving config.yaml
	var certInfo tlsutil.CertInfo
	if newTLS.Enabled {
		_, info, err := tlsutil.EnsureOrLoad(s.layout, newTLS)
		if err != nil {
			writeSecError(w, http.StatusBadRequest, err.Error())
			return
		}
		certInfo = info
	} else {
		certInfo, _ = tlsutil.Inspect(s.layout, newTLS)
	}

	s.mu.Lock()
	prevTLS := s.cfg.Server.TLS
	s.cfg.Server.TLS = newTLS
	err := config.Save(s.layout.ConfigFile(), s.cfg)
	if err != nil {
		s.cfg.Server.TLS = prevTLS
		s.mu.Unlock()
		writeSecError(w, http.StatusInternalServerError, "config.yaml の保存に失敗しました: "+err.Error())
		return
	}
	s.mu.Unlock()

	if s.logger != nil {
		s.logger.Info("security", "SSL/TLS 設定を更新しました", map[string]any{
			"enabled": newTLS.Enabled,
			"mode":    certInfo.Mode,
		})
	}

	msg := "SSL (HTTPS) 設定を保存しました。反映するにはタスクトレイの「サービスを再起動」または `otokuman-ctl --restart` を実行してください。"
	if !newTLS.Enabled {
		msg = "SSL (HTTPS) を無効に設定しました。反映するにはサービスを再起動してください。"
	}
	writeSecJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"tls":              certInfo,
		"restart_required": true,
		"message":          msg,
	})
}

func (s *Service) HandleRegenerateSelfSigned(w http.ResponseWriter, r *http.Request) {
	info, err := tlsutil.RegenerateSelfSigned(s.layout)
	if err != nil {
		writeSecError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.logger != nil {
		s.logger.Info("security", "自己署名 SSL 証明書を再生成しました", map[string]any{
			"not_after": info.NotAfter,
		})
	}
	writeSecJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"tls":              info,
		"restart_required": true,
		"message":          "自己署名証明書を再生成しました。反映するにはサービスを再起動してください。",
	})
}

func decodeSecJSON(r *http.Request, dst any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func writeSecJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeSecError(w http.ResponseWriter, status int, msg string) {
	writeSecJSON(w, status, map[string]any{"error": msg})
}
