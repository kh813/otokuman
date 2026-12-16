package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   ServerConfig `yaml:"server"`
	Auth     AuthConfig   `yaml:"auth"`
	OCR      OCRConfig    `yaml:"ocr"`
	Upload   UploadConfig `yaml:"upload"`
	Notify   NotifyConfig `yaml:"notify"`
	Update   UpdateConfig `yaml:"update"`
	Backup   BackupConfig `yaml:"backup"`
	Timezone string       `yaml:"timezone"`
}

type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CertFile string `yaml:"cert_file,omitempty"`
	KeyFile  string `yaml:"key_file,omitempty"`
}

type ServerConfig struct {
	Listen    string    `yaml:"listen"`
	PublicURL string    `yaml:"public_url"`
	StaticDir string    `yaml:"static_dir"`
	TLS       TLSConfig `yaml:"tls,omitempty"`
}

type AuthConfig struct {
	Mode              string   `yaml:"mode"`
	TeamDomain        string   `yaml:"team_domain"`
	Audience          string   `yaml:"audience"`
	AllowedEmails     []string `yaml:"allowed_emails"`
	BasicUsername     string   `yaml:"basic_username,omitempty"`
	BasicPasswordHash string   `yaml:"basic_password_hash,omitempty"`
}

type OCRConfig struct {
	Provider      string `yaml:"provider"`
	BaseURL       string `yaml:"base_url"`
	Model         string `yaml:"model"`
	PythonBin     string `yaml:"python_bin,omitempty"`
	TimeoutSec    int    `yaml:"timeout_sec"`
	MaxImagePx    int    `yaml:"max_image_px"`
	KeepAlive     string `yaml:"keep_alive"`
	SaveRawText   bool   `yaml:"save_raw_text,omitempty"`
	RateLimitPerM int    `yaml:"rate_limit_per_min,omitempty"`
}

type UploadConfig struct {
	MaxBytes    int64 `yaml:"max_bytes"`
	TmpTTLHours int   `yaml:"tmp_ttl_hours"`
	MaxPixels   int64 `yaml:"max_pixels,omitempty"`
}

type NotifyDestination struct {
	ID      string `yaml:"id"`
	Type    string `yaml:"type"`
	Env     string `yaml:"env"`
	Enabled bool   `yaml:"enabled"`
}

type NotifyConfig struct {
	Enabled           bool                `yaml:"enabled"`
	Time              string              `yaml:"time"`
	DaysBefore        []int               `yaml:"days_before"`
	RequestTimeoutSec int                 `yaml:"request_timeout_sec"`
	RetryDelaysSec    []int               `yaml:"retry_delays_sec"`
	Destinations      []NotifyDestination `yaml:"destinations"`
}

type UpdateConfig struct {
	CheckEnabled       bool   `yaml:"check_enabled"`
	CheckIntervalHours int    `yaml:"check_interval_hours"`
	Channel            string `yaml:"channel"`
	AutoApply          bool   `yaml:"auto_apply"`
	ApplyTime          string `yaml:"apply_time"`
	ApplyChannel       string `yaml:"apply_channel"`
	CatchUpHours       int    `yaml:"catch_up_hours"`
	NotifyResult       bool   `yaml:"notify_result"`
	HealthTimeoutSec   int    `yaml:"health_timeout_sec"`
}

type BackupConfig struct {
	Enabled bool   `yaml:"enabled"`
	Time    string `yaml:"time"`
	Keep    int    `yaml:"keep"`
	CopyTo  string `yaml:"copy_to"`
}

// Default returns the default configuration specified in section 12 of the spec.
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Listen:    "0.0.0.0:8080",
			PublicURL: "",
			StaticDir: "",
		},
		Auth: AuthConfig{
			Mode:          "none",
			TeamDomain:    "",
			Audience:      "",
			AllowedEmails: []string{},
		},
		OCR: OCRConfig{
			Provider:      "ollama",
			BaseURL:       "http://127.0.0.1:11434",
			Model:         "",
			TimeoutSec:    120,
			MaxImagePx:    1600,
			KeepAlive:     "5m",
			SaveRawText:   false,
			RateLimitPerM: 10,
		},
		Upload: UploadConfig{
			MaxBytes:    10485760, // 10MB
			TmpTTLHours: 24,
			MaxPixels:   25_000_000, // 25MP anti-decompression-bomb limit
		},
		Notify: NotifyConfig{
			Enabled:           true,
			Time:              "09:00",
			DaysBefore:        []int{30, 7, 3, 1, 0},
			RequestTimeoutSec: 10,
			RetryDelaysSec:    []int{60, 300, 1800},
			Destinations: []NotifyDestination{
				{
					ID:      "googlechat-main",
					Type:    "googlechat",
					Env:     "APP_WEBHOOK_GOOGLECHAT_MAIN_URL",
					Enabled: true,
				},
				{
					ID:      "slack-main",
					Type:    "slack",
					Env:     "APP_WEBHOOK_SLACK_MAIN_URL",
					Enabled: true,
				},
			},
		},
		Update: UpdateConfig{
			CheckEnabled:       true,
			CheckIntervalHours: 24,
			Channel:            "stable",
			AutoApply:          true,
			ApplyTime:          "03:30",
			ApplyChannel:       "stable",
			CatchUpHours:       12,
			NotifyResult:       true,
			HealthTimeoutSec:   60,
		},
		Backup: BackupConfig{
			Enabled: true,
			Time:    "03:00",
			Keep:    14,
			CopyTo:  "",
		},
		Timezone: "Asia/Tokyo",
	}
}

// ValidateOptions controls strictness of runtime validation.
type ValidateOptions struct {
	AllowNoAuth      bool // true only when explicit dev flag is passed
	RequireServeAuth bool // true when actually starting HTTP serve
}

// LoadOrInit loads config.yaml from path, generating the default file if it does not exist.
// Existing config files are never overwritten.
func LoadOrInit(path string) (*Config, bool, error) {
	created := false
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		def := Default()
		if err := writeDefaultAtomic(path, def); err != nil {
			return nil, false, err
		}
		created = true
	} else if err != nil {
		return nil, false, fmt.Errorf("設定ファイルの確認に失敗しました: %w", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, created, fmt.Errorf("設定ファイルの読み込みに失敗しました: %w", err)
	}

	cfg := Default()
	// Reset slices so YAML explicitly overriding with empty list works cleanly.
	var probe struct {
		Notify *struct {
			DaysBefore     *[]int               `yaml:"days_before"`
			RetryDelaysSec *[]int               `yaml:"retry_delays_sec"`
			Destinations   *[]NotifyDestination `yaml:"destinations"`
		} `yaml:"notify"`
	}
	if err := yaml.Unmarshal(raw, &probe); err != nil {
		return nil, created, fmt.Errorf("設定ファイル (YAML) の構文が不正です: %w", err)
	}
	if probe.Notify != nil {
		if probe.Notify.DaysBefore != nil {
			cfg.Notify.DaysBefore = nil
		}
		if probe.Notify.RetryDelaysSec != nil {
			cfg.Notify.RetryDelaysSec = nil
		}
		if probe.Notify.Destinations != nil {
			cfg.Notify.Destinations = nil
		}
	}

	if err := yaml.Unmarshal(raw, cfg); err != nil {
		return nil, created, fmt.Errorf("設定ファイル (YAML) の解析に失敗しました: %w", err)
	}

	if cfg.Upload.MaxPixels <= 0 {
		cfg.Upload.MaxPixels = 25_000_000
	}
	if cfg.OCR.RateLimitPerM <= 0 {
		cfg.OCR.RateLimitPerM = 10
	}
	if cfg.Timezone == "" {
		cfg.Timezone = "Asia/Tokyo"
	}

	if err := cfg.Validate(ValidateOptions{}); err != nil {
		return nil, created, err
	}
	return cfg, created, nil
}

// Save writes cfg to path atomically.
func Save(path string, cfg *Config) error {
	if err := cfg.Validate(ValidateOptions{}); err != nil {
		return err
	}
	return writeDefaultAtomic(path, cfg)
}

func writeDefaultAtomic(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("設定ディレクトリの作成に失敗しました: %w", err)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		_ = enc.Close()
		return fmt.Errorf("設定のシリアライズに失敗しました: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("設定のシリアライズ完了に失敗しました: %w", err)
	}
	data := buf.Bytes()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("設定ファイルの書き込みに失敗しました: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("設定ファイルの配置に失敗しました: %w", err)
	}
	return nil
}

// Validate checks structural and security invariants of the configuration.
func (c *Config) Validate(opts ValidateOptions) error {
	// 1. Server listen must be valid host:port (0.0.0.0, ::, loopback, or private LAN IP)
	host, port, err := net.SplitHostPort(c.Server.Listen)
	if err != nil || port == "" {
		return fmt.Errorf("server.listen が不正です (%q): host:port 形式で指定してください", c.Server.Listen)
	}
	if !IsAllowedListenHost(host) {
		return fmt.Errorf("server.listen には 0.0.0.0 / ループバック / プライベート LAN IP のみ指定できます: %q", c.Server.Listen)
	}

	if c.Server.PublicURL != "" {
		u, err := url.Parse(c.Server.PublicURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return fmt.Errorf("server.public_url が不正です: %q", c.Server.PublicURL)
		}
	}

	if (strings.TrimSpace(c.Server.TLS.CertFile) == "") != (strings.TrimSpace(c.Server.TLS.KeyFile) == "") {
		return fmt.Errorf("server.tls.cert_file と server.tls.key_file は両方指定するか、両方空（自己署名証明書を自動生成）にしてください")
	}

	// 2. Auth validation (Cloudflare Access / built-in Basic password lock / none)
	switch c.Auth.Mode {
	case "cf_access":
		if opts.RequireServeAuth {
			if strings.TrimSpace(c.Auth.TeamDomain) == "" || c.Auth.TeamDomain == "yourteam.cloudflareaccess.com" {
				return fmt.Errorf("auth.team_domain を設定してください")
			}
			if strings.TrimSpace(c.Auth.Audience) == "" {
				return fmt.Errorf("auth.audience (AUD タグ) を設定してください")
			}
		}
	case "basic":
		// Built-in Basic authentication (credentials may come from config hash or DB)
	case "none":
		// Local / LAN access without external auth (default; DB-backed password lock may still be enabled via UI)
	default:
		return fmt.Errorf("auth.mode が不正です (%q): none, basic, cf_access のいずれかを指定してください", c.Auth.Mode)
	}

	// 3. OCR validation (loopback-only to prevent external OCR leakage)
	switch c.OCR.Provider {
	case "ollama", "openai_compat":
		if err := ValidateLoopbackURL(c.OCR.BaseURL); err != nil {
			return fmt.Errorf("ocr.base_url が不正です: %w", err)
		}
	case "rapidocr":
		// Local Python subprocess (RapidOCR ONNX): no external HTTP endpoint needed.
	default:
		return fmt.Errorf("ocr.provider が不正です (%q): rapidocr, ollama, openai_compat のいずれかを指定してください", c.OCR.Provider)
	}
	if c.OCR.TimeoutSec <= 0 || c.OCR.TimeoutSec > 600 {
		return fmt.Errorf("ocr.timeout_sec は 1〜600 秒の範囲で指定してください: %d", c.OCR.TimeoutSec)
	}
	if c.OCR.MaxImagePx < 256 || c.OCR.MaxImagePx > 4096 {
		return fmt.Errorf("ocr.max_image_px は 256〜4096 の範囲で指定してください: %d", c.OCR.MaxImagePx)
	}

	// 4. Upload validation
	if c.Upload.MaxBytes <= 0 || c.Upload.MaxBytes > 50*1024*1024 {
		return fmt.Errorf("upload.max_bytes は 1〜52428800 (50MB) の範囲で指定してください: %d", c.Upload.MaxBytes)
	}
	if c.Upload.TmpTTLHours <= 0 {
		return fmt.Errorf("upload.tmp_ttl_hours は 1 以上で指定してください: %d", c.Upload.TmpTTLHours)
	}

	// 5. Notify validation
	if err := validateHHMM("notify.time", c.Notify.Time); err != nil {
		return err
	}
	if c.Notify.RequestTimeoutSec <= 0 || c.Notify.RequestTimeoutSec > 120 {
		return fmt.Errorf("notify.request_timeout_sec は 1〜120 の範囲で指定してください")
	}
	for _, d := range c.Notify.DaysBefore {
		if d < 0 || d > 3650 {
			return fmt.Errorf("notify.days_before に不正な値が含まれています: %d", d)
		}
	}
	seenDest := make(map[string]struct{})
	for _, dest := range c.Notify.Destinations {
		if strings.TrimSpace(dest.ID) == "" {
			return fmt.Errorf("notify.destinations[].id は必須です")
		}
		if _, dup := seenDest[dest.ID]; dup {
			return fmt.Errorf("notify.destinations[].id が重複しています: %q", dest.ID)
		}
		seenDest[dest.ID] = struct{}{}
		if dest.Type != "googlechat" && dest.Type != "slack" {
			return fmt.Errorf("notify.destinations[%s].type が不正です (%q): googlechat または slack のみ対応しています", dest.ID, dest.Type)
		}
		if strings.TrimSpace(dest.Env) == "" {
			return fmt.Errorf("notify.destinations[%s].env は必須です", dest.ID)
		}
		if strings.Contains(dest.Env, "://") || strings.ContainsAny(dest.Env, " \t\r\n") {
			return fmt.Errorf("notify.destinations[%s].env には URL 本体ではなく環境変数名を指定してください", dest.ID)
		}
	}

	// 6. Update validation
	if c.Update.Channel != "stable" && c.Update.Channel != "prerelease" {
		return fmt.Errorf("update.channel が不正です (%q): stable または prerelease を指定してください", c.Update.Channel)
	}
	if c.Update.ApplyChannel != "stable" {
		return fmt.Errorf("update.apply_channel は stable のみ許可されています (prerelease の自動適用は禁止): %q", c.Update.ApplyChannel)
	}
	if err := validateHHMM("update.apply_time", c.Update.ApplyTime); err != nil {
		return err
	}
	if c.Update.CatchUpHours < 0 || c.Update.CatchUpHours > 24 {
		return fmt.Errorf("update.catch_up_hours は 0〜24 の範囲で指定してください")
	}
	if c.Update.HealthTimeoutSec <= 0 || c.Update.HealthTimeoutSec > 600 {
		return fmt.Errorf("update.health_timeout_sec は 1〜600 の範囲で指定してください")
	}

	// 7. Backup validation
	if err := validateHHMM("backup.time", c.Backup.Time); err != nil {
		return err
	}
	if c.Backup.Keep <= 0 || c.Backup.Keep > 365 {
		return fmt.Errorf("backup.keep は 1〜365 の範囲で指定してください")
	}

	// 8. Timezone validation
	if c.Timezone != "Asia/Tokyo" {
		return fmt.Errorf("timezone は Asia/Tokyo 固定です: %q", c.Timezone)
	}

	return nil
}

// IsLoopbackHost reports whether host resolves strictly to loopback without performing external DNS.
func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsAllowedListenHost allows 0.0.0.0, ::, loopback, and private/link-local LAN IPs.
func IsAllowedListenHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return true
	}
	if IsLoopbackHost(h) {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsUnspecified() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// IsLocalOrPrivateHost reports whether host is loopback, private LAN IP, or a .local hostname.
func IsLocalOrPrivateHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return false
	}
	if IsLoopbackHost(h) || strings.HasSuffix(strings.ToLower(h), ".local") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// ValidateLoopbackURL ensures an HTTP(S) URL points strictly to a loopback address.
func ValidateLoopbackURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("URL の解析に失敗しました: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("http または https のみ許可されています: %q", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("URL にユーザー情報を含めることはできません")
	}
	if !IsLoopbackHost(u.Hostname()) {
		return fmt.Errorf("外部ホストへの送信は禁止されています (ループバックのみ許可): %q", u.Hostname())
	}
	return nil
}

func validateHHMM(field, v string) error {
	if len(v) != 5 || v[2] != ':' {
		return fmt.Errorf("%s は HH:MM 形式で指定してください: %q", field, v)
	}
	h := int(v[0]-'0')*10 + int(v[1]-'0')
	m := int(v[3]-'0')*10 + int(v[4]-'0')
	if v[0] < '0' || v[0] > '9' || v[1] < '0' || v[1] > '9' ||
		v[3] < '0' || v[3] > '9' || v[4] < '0' || v[4] > '9' ||
		h < 0 || h > 23 || m < 0 || m > 59 {
		return fmt.Errorf("%s は 00:00〜23:59 の範囲で指定してください: %q", field, v)
	}
	return nil
}
