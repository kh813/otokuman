package api

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"

	"otokuman/internal/config"
)

const (
	HeaderRequestedWith = "X-Requested-With"
	HeaderCSRFToken     = "X-CSRF-Token"
)

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /healthz and /readyz are available locally without authentication (spec section 10).
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}

		// 1. Built-in HTTP Basic password lock (active via DB or config.yaml auth.mode=basic)
		if s.basicLock != nil && s.basicLock.IsEnabled() {
			ok, rateLimited := s.basicLock.CheckRequest(r)
			if rateLimited {
				if s.logger != nil {
					s.logger.Warn("auth", "Basic 認証の連続失敗により一時ロック中です", map[string]any{
						"path":   r.URL.Path,
						"method": r.Method,
					})
				}
				w.Header().Set("Retry-After", "30")
				writeError(w, http.StatusTooManyRequests, "パスワード入力の失敗が規定回数を超えました。30秒後にもう一度お試しください。")
				return
			}
			if !ok {
				if s.logger != nil {
					s.logger.Warn("auth", "Basic 認証に失敗しました", map[string]any{
						"path":   r.URL.Path,
						"method": r.Method,
					})
				}
				w.Header().Set("WWW-Authenticate", `Basic realm="otokuman", charset="UTF-8"`)
				writeError(w, http.StatusUnauthorized, "パスワードロックが有効です。ユーザー名とパスワードを入力してください。")
				return
			}
		}

		// 2. Optional Cloudflare Access JWT verification
		if s.verifier == nil || s.verifier.Mode() != "cf_access" {
			next.ServeHTTP(w, r)
			return
		}

		tok := s.extractJWT(r)
		if _, err := s.verifier.Verify(r.Context(), tok); err != nil {
			if s.logger != nil {
				s.logger.Warn("auth", "認証に失敗しました", map[string]any{
					"path":   r.URL.Path,
					"method": r.Method,
					"reason": err.Error(),
				})
			}
			writeError(w, http.StatusUnauthorized, "認証に失敗しました。Cloudflare Access からログインしてください。")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withCSRFAndOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isStateChangingMethod(r.Method) {
			// 1. Validate Origin if present (exact match against allowed origins).
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
				if !s.isAllowedOrigin(origin, r) {
					writeError(w, http.StatusForbidden, "許可されていない Origin からのリクエストです。")
					return
				}
			}
			// 2. Require custom header (CSRF defense without CORS).
			if strings.TrimSpace(r.Header.Get(HeaderRequestedWith)) == "" &&
				strings.TrimSpace(r.Header.Get(HeaderCSRFToken)) == "" {
				writeError(w, http.StatusForbidden, "CSRF 検証に失敗しました（必須ヘッダが不足しています）。")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withMaintenance(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.IsMaintenance() && isStateChangingMethod(r.Method) {
			writeError(w, http.StatusServiceUnavailable, "アップデート処理中のため現在書き込みを受け付けていません。しばらくお待ちください。")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isStateChangingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (s *Server) buildAllowedOrigins() map[string]struct{} {
	allowed := make(map[string]struct{})
	if s.cfg.Server.PublicURL != "" {
		if u, err := url.Parse(s.cfg.Server.PublicURL); err == nil && u.Scheme != "" && u.Host != "" {
			allowed[u.Scheme+"://"+u.Host] = struct{}{}
		}
	}
	if host, port, err := net.SplitHostPort(s.cfg.Server.Listen); err == nil {
		schemes := []string{"http", "https"}
		for _, sch := range schemes {
			if host == "" || host == "0.0.0.0" || host == "::" {
				allowed[sch+"://127.0.0.1:"+port] = struct{}{}
				allowed[sch+"://localhost:"+port] = struct{}{}
			} else {
				allowed[sch+"://"+net.JoinHostPort(host, port)] = struct{}{}
				if host == "127.0.0.1" {
					allowed[sch+"://localhost:"+port] = struct{}{}
				}
			}
		}
	}
	return allowed
}

func (s *Server) isAllowedOrigin(origin string, r *http.Request) bool {
	origin = strings.TrimRight(origin, "/")
	if _, ok := s.allowedOrigins[origin]; ok {
		return true
	}
	// In local/LAN modes (none or built-in basic), allow exact same-origin requests via loopback or private LAN IP (HTTP & HTTPS).
	if (s.cfg.Auth.Mode == "none" || s.cfg.Auth.Mode == "basic") && r.Host != "" {
		if origin == "http://"+r.Host || origin == "https://"+r.Host {
			h := r.Host
			if hostOnly, _, err := net.SplitHostPort(h); err == nil {
				h = hostOnly
			}
			if config.IsLocalOrPrivateHost(h) {
				return true
			}
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}
