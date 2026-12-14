package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"otokuman/internal/config"
	"otokuman/internal/logging"
)

// ValidateWebhookURL enforces spec section 8.5:
// HTTPS only, port 443, no userinfo, exact host allowlist (chat.googleapis.com / hooks.slack.com).
func ValidateWebhookURL(destType, rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("Webhook URL が設定されていません")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("Webhook URL の形式が不正です")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("Webhook URL は HTTPS のみ許可されています")
	}
	if u.User != nil {
		return fmt.Errorf("Webhook URL にユーザー情報を含めることはできません")
	}
	if port := u.Port(); port != "" && port != "443" {
		return fmt.Errorf("Webhook URL のポートは 443 のみ許可されています")
	}
	host := strings.ToLower(u.Hostname())
	switch destType {
	case "googlechat":
		if host != "chat.googleapis.com" {
			return fmt.Errorf("Google Chat Webhook は chat.googleapis.com のみ許可されています")
		}
	case "slack":
		if host != "hooks.slack.com" {
			return fmt.Errorf("Slack Webhook は hooks.slack.com のみ許可されています")
		}
	default:
		return fmt.Errorf("未対応の Webhook 種別です: %s", destType)
	}
	if u.Path == "" || u.Path == "/" {
		return fmt.Errorf("Webhook URL のパスが不足しています")
	}
	return nil
}

// MaskWebhookURL redacts the secret path/query portions of a webhook URL for UI display.
func MaskWebhookURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "（未設定）"
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "（不正なURL）"
	}
	segs := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	prefix := ""
	if len(segs) > 0 && segs[0] != "" {
		prefix = "/" + segs[0]
	}
	return fmt.Sprintf("%s://%s%s/***", u.Scheme, u.Host, prefix)
}

// ExpiryItem represents a voucher included in an expiry reminder notification.
// Notice that code/PIN and image paths are intentionally excluded (spec section 8.4).
type ExpiryItem struct {
	VoucherID       int64
	Issuer          string
	Title           string
	RemainingAmount int64
	Unit            string
	ExpiresAt       string
	DaysLeft        int
	Threshold       int
}

// FormatExpiryMessage builds the batched Japanese webhook body (spec section 8.4).
func FormatExpiryMessage(items []ExpiryItem, publicURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "【優待券の期限が近づいています】%d件\n", len(items))
	for _, it := range items {
		rem := formatWithCommas(it.RemainingAmount)
		if it.DaysLeft <= 0 {
			fmt.Fprintf(&b, "・本日まで %s %s 残%s%s\n", it.Issuer, it.Title, rem, it.Unit)
		} else {
			fmt.Fprintf(&b, "・あと%d日（%s）%s %s 残%s%s\n", it.DaysLeft, it.ExpiresAt, it.Issuer, it.Title, rem, it.Unit)
		}
	}
	if u := strings.TrimSpace(publicURL); u != "" {
		if !strings.HasSuffix(u, "/") {
			u += "/"
		}
		b.WriteString(u)
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatTestMessage builds a test webhook payload clearly marked as a test (spec section 8.5).
func FormatTestMessage(destID string) string {
	return fmt.Sprintf("【テスト通知】otokuman からの Webhook 接続テストです（送信先: %s）。本番の期限通知ではありません。", destID)
}

func formatWithCommas(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var out []byte
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
	}
	for i := rem; i < len(s); i += 3 {
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, s[i:i+3]...)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// Sender sends a text payload to a configured webhook destination.
type Sender interface {
	Send(ctx context.Context, dest config.NotifyDestination, text string) error
	LookupURL(envName string) string
}

// URLSender is an optional extension of Sender allowing delivery to an explicit URL
// (such as a Webhook URL persisted in SQLite via the Web UI).
type URLSender interface {
	SendToURL(ctx context.Context, destType, rawURL, text string) error
}

// WebhookSender sends HTTP POST {"text": ...} requests without following redirects.
type WebhookSender struct {
	client             *http.Client
	envLookup          func(string) string
	skipHostValidation bool // strictly for unit tests using local httptest.Server
}

type SenderOption func(*WebhookSender)

func WithEnvLookup(fn func(string) string) SenderOption {
	return func(s *WebhookSender) { s.envLookup = fn }
}

func WithHTTPClient(c *http.Client) SenderOption {
	return func(s *WebhookSender) { s.client = c }
}

func WithSkipHostValidationForTest() SenderOption {
	return func(s *WebhookSender) { s.skipHostValidation = true }
}

func NewWebhookSender(timeoutSec int, opts ...SenderOption) *WebhookSender {
	if timeoutSec <= 0 {
		timeoutSec = 10
	}
	s := &WebhookSender{
		client: &http.Client{
			Timeout: time.Duration(timeoutSec) * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		envLookup: os.Getenv,
	}
	for _, o := range opts {
		o(s)
	}
	// Always ensure redirect following is disabled even if a custom client was injected.
	if s.client.CheckRedirect == nil {
		s.client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return s
}

func (s *WebhookSender) LookupURL(envName string) string {
	return strings.TrimSpace(s.envLookup(envName))
}

func (s *WebhookSender) Send(ctx context.Context, dest config.NotifyDestination, text string) error {
	rawURL := s.LookupURL(dest.Env)
	if rawURL == "" {
		return fmt.Errorf("環境変数 %s に Webhook URL が設定されていません", dest.Env)
	}
	return s.SendToURL(ctx, dest.Type, rawURL, text)
}

func (s *WebhookSender) SendToURL(ctx context.Context, destType, rawURL, text string) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("Webhook URL が設定されていません")
	}
	if !s.skipHostValidation {
		if err := ValidateWebhookURL(destType, rawURL); err != nil {
			return err
		}
	}

	payload, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("Webhook リクエストの作成に失敗しました")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("Webhook 送信エラー: %s", logging.SanitizeString(err.Error()))
	}
	defer resp.Body.Close()

	// Explicitly treat redirects (3xx) as failure (never follow redirects per spec 8.5)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("Webhook リダイレクト応答 (HTTP %d) は許可されていません", resp.StatusCode)
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := logging.SanitizeString(strings.TrimSpace(string(body)))
		if len(snippet) > 200 {
			snippet = snippet[:200] + "..."
		}
		return fmt.Errorf("Webhook 送信失敗 (HTTP %d): %s", resp.StatusCode, snippet)
	}
	return nil
}
