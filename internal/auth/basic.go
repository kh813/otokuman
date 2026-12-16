package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
)

const (
	defaultBasicUsername = "otokuman"
	pbkdf2Iterations     = 210_000
	pbkdf2SaltLen        = 16
	pbkdf2KeyLen         = 32
	minPasswordLen       = 6

	maxConsecutiveFails = 5
	lockoutDuration     = 30 * time.Second
)

// HashPassword hashes a plaintext password with PBKDF2-HMAC-SHA256 and a random 16-byte salt.
func HashPassword(password string) (string, error) {
	if len(password) < minPasswordLen {
		return "", fmt.Errorf("パスワードは %d 文字以上で設定してください", minPasswordLen)
	}
	salt := make([]byte, pbkdf2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("ソルトの生成に失敗しました: %w", err)
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLen)
	if err != nil {
		return "", fmt.Errorf("パスワードハッシュの計算に失敗しました: %w", err)
	}
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// VerifyPassword verifies a plaintext password against a stored PBKDF2-HMAC-SHA256 hash in constant time.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters < 10_000 || iters > 2_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	wantKey, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(wantKey) < 16 {
		return false
	}
	gotKey, err := pbkdf2.Key(sha256.New, password, salt, iters, len(wantKey))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(gotKey, wantKey) == 1
}

// BasicLockStatus represents non-sensitive status returned to the Web UI / CLI.
type BasicLockStatus struct {
	Enabled        bool   `json:"enabled"`
	Username       string `json:"username"`
	Source         string `json:"source"` // "config" | "db" | ""
	LockedByConfig bool   `json:"locked_by_config"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

type failBucket struct {
	fails       int
	lockedUntil time.Time
}

// BasicLockManager manages built-in HTTP Basic authentication state from config.yaml and SQLite DB.
type BasicLockManager struct {
	db  *db.DB
	clk clock.Clock

	mu          sync.RWMutex
	cfgEnabled  bool
	cfgUsername string
	cfgHash     string
	dbEnabled   bool
	dbUsername  string
	dbHash      string
	dbUpdatedAt string

	failMu      sync.Mutex
	failBuckets map[string]*failBucket
}

// NewBasicLockManager initializes Basic authentication state from config and SQLite DB.
func NewBasicLockManager(cfg config.AuthConfig, database *db.DB, clk clock.Clock) *BasicLockManager {
	if clk == nil {
		clk = clock.NewReal()
	}
	m := &BasicLockManager{
		db:          database,
		clk:         clk,
		failBuckets: make(map[string]*failBucket),
	}
	if cfg.Mode == "basic" && strings.TrimSpace(cfg.BasicPasswordHash) != "" {
		u := strings.TrimSpace(cfg.BasicUsername)
		if u == "" {
			u = defaultBasicUsername
		}
		m.cfgEnabled = true
		m.cfgUsername = u
		m.cfgHash = strings.TrimSpace(cfg.BasicPasswordHash)
	}
	_ = m.ReloadFromDB(context.Background())
	return m
}

// ReloadFromDB loads the persisted Basic auth credentials from SQLite if present.
func (m *BasicLockManager) ReloadFromDB(ctx context.Context) error {
	if m.db == nil || m.db.SQL() == nil {
		return nil
	}
	var enabled int
	var user, hash, updatedAt string
	err := m.db.SQL().QueryRowContext(ctx, `
		SELECT enabled, username, password_hash, updated_at
		FROM auth_basic_credentials WHERE id = 1
	`).Scan(&enabled, &user, &hash, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		m.mu.Lock()
		m.dbEnabled = false
		m.dbUsername = defaultBasicUsername
		m.dbHash = ""
		m.dbUpdatedAt = ""
		m.mu.Unlock()
		return nil
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(user) == "" {
		user = defaultBasicUsername
	}
	m.mu.Lock()
	m.dbEnabled = (enabled == 1 && strings.TrimSpace(hash) != "")
	m.dbUsername = strings.TrimSpace(user)
	m.dbHash = strings.TrimSpace(hash)
	m.dbUpdatedAt = updatedAt
	m.mu.Unlock()
	return nil
}

// IsEnabled reports whether HTTP Basic password lock is currently active.
func (m *BasicLockManager) IsEnabled() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfgEnabled || m.dbEnabled
}

// Status returns safe metadata for UI display (never includes password or hash).
func (m *BasicLockManager) Status() BasicLockStatus {
	if m == nil {
		return BasicLockStatus{Username: defaultBasicUsername}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cfgEnabled {
		return BasicLockStatus{
			Enabled:        true,
			Username:       m.cfgUsername,
			Source:         "config",
			LockedByConfig: true,
		}
	}
	u := m.dbUsername
	if u == "" {
		u = defaultBasicUsername
	}
	if m.dbEnabled {
		return BasicLockStatus{
			Enabled:   true,
			Username:  u,
			Source:    "db",
			UpdatedAt: m.dbUpdatedAt,
		}
	}
	return BasicLockStatus{
		Enabled:   false,
		Username:  u,
		Source:    "",
		UpdatedAt: m.dbUpdatedAt,
	}
}

func (m *BasicLockManager) activeCreds() (enabled bool, username, hash string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cfgEnabled {
		return true, m.cfgUsername, m.cfgHash
	}
	return m.dbEnabled, m.dbUsername, m.dbHash
}

// SetPassword enables (or updates) Basic authentication in SQLite DB and activates it immediately.
func (m *BasicLockManager) SetPassword(ctx context.Context, username, password string) (BasicLockStatus, error) {
	if m.db == nil || m.db.SQL() == nil {
		return BasicLockStatus{}, fmt.Errorf("データベースが利用できないためパスワードを保存できません")
	}
	m.mu.RLock()
	lockedByCfg := m.cfgEnabled
	m.mu.RUnlock()
	if lockedByCfg {
		return BasicLockStatus{}, fmt.Errorf("config.yaml の auth.basic_password_hash が設定されているため、config.yaml 側を編集してください")
	}

	u := strings.TrimSpace(username)
	if u == "" {
		u = defaultBasicUsername
	}
	if strings.ContainsAny(u, ":\r\n") {
		return BasicLockStatus{}, fmt.Errorf("ユーザー名にコロン (:) や改行は使用できません")
	}
	hash, err := HashPassword(password)
	if err != nil {
		return BasicLockStatus{}, err
	}
	nowStr := m.clk.NowRFC3339()
	if err := m.db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO auth_basic_credentials (id, enabled, username, password_hash, updated_at)
			VALUES (1, 1, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				enabled = 1,
				username = excluded.username,
				password_hash = excluded.password_hash,
				updated_at = excluded.updated_at
		`, u, hash, nowStr)
		return err
	}); err != nil {
		return BasicLockStatus{}, fmt.Errorf("パスワードロックの保存に失敗しました: %w", err)
	}

	m.mu.Lock()
	m.dbEnabled = true
	m.dbUsername = u
	m.dbHash = hash
	m.dbUpdatedAt = nowStr
	m.mu.Unlock()
	m.resetAllFailures()
	return m.Status(), nil
}

// Disable turns off DB-backed Basic authentication. When forceAdmin is false (Web UI),
// currentPassword must match the active password.
func (m *BasicLockManager) Disable(ctx context.Context, currentPassword string, forceAdmin bool) (BasicLockStatus, error) {
	if m.db == nil || m.db.SQL() == nil {
		return BasicLockStatus{}, fmt.Errorf("データベースが利用できません")
	}
	m.mu.RLock()
	lockedByCfg := m.cfgEnabled
	curEnabled := m.dbEnabled
	curHash := m.dbHash
	m.mu.RUnlock()
	if lockedByCfg {
		return BasicLockStatus{}, fmt.Errorf("config.yaml の auth.mode=basic / basic_password_hash で固定されているため、config.yaml から解除してください")
	}
	if !forceAdmin && curEnabled {
		if !VerifyPassword(currentPassword, curHash) {
			return BasicLockStatus{}, fmt.Errorf("現在のパスワードが一致しません")
		}
	}

	nowStr := m.clk.NowRFC3339()
	if err := m.db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO auth_basic_credentials (id, enabled, username, password_hash, updated_at)
			VALUES (1, 0, ?, '', ?)
			ON CONFLICT(id) DO UPDATE SET
				enabled = 0,
				password_hash = '',
				updated_at = excluded.updated_at
		`, defaultBasicUsername, nowStr)
		return err
	}); err != nil {
		return BasicLockStatus{}, fmt.Errorf("パスワードロックの解除に失敗しました: %w", err)
	}

	m.mu.Lock()
	m.dbEnabled = false
	m.dbHash = ""
	m.dbUpdatedAt = nowStr
	m.mu.Unlock()
	m.resetAllFailures()
	return m.Status(), nil
}

// CheckRequest validates HTTP Basic Authorization header on r with per-IP brute-force protection.
func (m *BasicLockManager) CheckRequest(r *http.Request) (ok bool, rateLimited bool) {
	enabled, wantUser, wantHash := m.activeCreds()
	if !enabled {
		return true, false
	}

	clientIP := clientIPFromRequest(r)
	now := m.clk.Now()

	m.failMu.Lock()
	b, exists := m.failBuckets[clientIP]
	if exists && now.Before(b.lockedUntil) {
		m.failMu.Unlock()
		return false, true
	}
	m.failMu.Unlock()

	user, pass, hasAuth := r.BasicAuth()
	if !hasAuth {
		return false, false
	}
	userMatch := subtle.ConstantTimeCompare([]byte(user), []byte(wantUser)) == 1
	passMatch := VerifyPassword(pass, wantHash)
	if userMatch && passMatch {
		m.failMu.Lock()
		delete(m.failBuckets, clientIP)
		m.failMu.Unlock()
		return true, false
	}

	m.failMu.Lock()
	if b == nil {
		b = &failBucket{}
		m.failBuckets[clientIP] = b
	}
	b.fails++
	if b.fails >= maxConsecutiveFails {
		b.lockedUntil = now.Add(lockoutDuration)
		b.fails = 0
	}
	m.failMu.Unlock()
	return false, false
}

func (m *BasicLockManager) resetAllFailures() {
	m.failMu.Lock()
	m.failBuckets = make(map[string]*failBucket)
	m.failMu.Unlock()
}

func clientIPFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}
