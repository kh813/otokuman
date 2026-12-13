package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/domain"
	"otokuman/internal/repo"
)

func TestValidateAndMaskWebhookURL(t *testing.T) {
	if err := ValidateWebhookURL("googlechat", "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t"); err != nil {
		t.Fatalf("valid googlechat failed: %v", err)
	}
	if err := ValidateWebhookURL("slack", "https://hooks.slack.com/services/T00/B00/SECRET"); err != nil {
		t.Fatalf("valid slack failed: %v", err)
	}

	bad := [][2]string{
		{"googlechat", "http://chat.googleapis.com/v1/spaces/AAA"},
		{"googlechat", "https://chat.googleapis.com:8443/v1/spaces/AAA"},
		{"googlechat", "https://user:pass@chat.googleapis.com/v1/spaces/AAA"},
		{"googlechat", "https://hooks.slack.com/services/T00/B00/SECRET"},
		{"slack", "https://evil.example.com/services/T00/B00/SECRET"},
		{"slack", "https://hooks.slack.com/"},
	}
	for _, b := range bad {
		if err := ValidateWebhookURL(b[0], b[1]); err == nil {
			t.Errorf("expected ValidateWebhookURL(%q, %q) to fail", b[0], b[1])
		}
	}

	masked := MaskWebhookURL("https://hooks.slack.com/services/T000/B000/TOPSECRET")
	if strings.Contains(masked, "TOPSECRET") || !strings.HasPrefix(masked, "https://hooks.slack.com/services/***") {
		t.Fatalf("unexpected masked URL: %q", masked)
	}
}

func TestWebhookSenderBlocksRedirects(t *testing.T) {
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()

	sender := NewWebhookSender(5,
		WithSkipHostValidationForTest(),
		WithEnvLookup(func(string) string { return redirectSrv.URL }),
	)
	err := sender.Send(context.Background(), config.NotifyDestination{
		ID: "slack-main", Type: "slack", Env: "TEST_ENV", Enabled: true,
	}, "hello")
	if err == nil || !strings.Contains(err.Error(), "リダイレクト") {
		t.Fatalf("expected redirect rejection error, got %v", err)
	}
}

func TestFormatExpiryMessageExcludesSecrets(t *testing.T) {
	msg := FormatExpiryMessage([]ExpiryItem{
		{VoucherID: 1, Issuer: "○○外食", Title: "食事券", RemainingAmount: 3, Unit: "枚", ExpiresAt: "2027-01-20", DaysLeft: 7},
		{VoucherID: 2, Issuer: "△△鉄道", Title: "乗車券", RemainingAmount: 5000, Unit: "円", ExpiresAt: "2027-01-14", DaysLeft: 1},
		{VoucherID: 3, Issuer: "××", Title: "ポイント", RemainingAmount: 2000, Unit: "pt", ExpiresAt: "2027-01-13", DaysLeft: 0},
	}, "https://vouchers.example.com")

	for _, want := range []string{
		"【優待券の期限が近づいています】3件",
		"あと7日（2027-01-20）○○外食 食事券 残3枚",
		"あと1日（2027-01-14）△△鉄道 乗車券 残5,000円",
		"本日まで ×× ポイント 残2,000pt",
		"https://vouchers.example.com/",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing %q:\n%s", want, msg)
		}
	}
}

func TestNotificationSchedulerIsolationCatchupRetryAndExpiryChange(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	database, err := db.Open(filepath.Join(tmp, "notify.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	fc := clock.NewFixed(time.Date(2026, 12, 13, 9, 0, 0, 0, clock.JST()))
	if _, _, err := database.Migrate(ctx, "", fc); err != nil {
		t.Fatal(err)
	}
	repository := repo.New(database, fc)

	// Setup two mock webhook servers: Google Chat (succeeds) and Slack (initially fails with 500)
	var mu sync.Mutex
	var gchatMsgs, slackMsgs []string
	var slackFail atomic.Bool
	slackFail.Store(true)

	gchatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gchatMsgs = append(gchatMsgs, body.Text)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer gchatSrv.Close()

	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slackFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("server error"))
			return
		}
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		slackMsgs = append(slackMsgs, body.Text)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer slackSrv.Close()

	cfg := config.Default()
	cfg.Notify.RetryDelaysSec = []int{60, 300, 1800}

	sender := NewWebhookSender(5,
		WithSkipHostValidationForTest(),
		WithEnvLookup(func(k string) string {
			switch k {
			case "APP_WEBHOOK_GOOGLECHAT_MAIN_URL":
				return gchatSrv.URL
			case "APP_WEBHOOK_SLACK_MAIN_URL":
				return slackSrv.URL
			default:
				return ""
			}
		}),
	)
	svc := NewService(cfg, database, sender, fc, nil)

	// Create voucher expiring in 2 days (2026-12-15) -> crosses thresholds 30, 7, 3 simultaneously!
	// Also include a secret code to verify it NEVER leaks into webhook text!
	exp2d := "2026-12-15"
	secretCode := "SECRET-PIN-987654"
	v, err := repository.CreateVoucher(ctx, repo.CreateVoucherInput{
		Issuer:        "テスト社",
		Title:         "お食事券",
		Kind:          domain.KindAmount,
		InitialAmount: 5000,
		Unit:          "円",
		ExpiresAt:     &exp2d,
		Code:          &secretCode,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. RunDueChecks: gchat succeeds, slack fails (isolated!), thresholds 7 and 30 marked skipped, only threshold 3 sent.
	if err := svc.RunDueChecks(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	if len(gchatMsgs) != 1 {
		t.Fatalf("expected 1 gchat message, got %d", len(gchatMsgs))
	}
	if strings.Contains(gchatMsgs[0], secretCode) {
		t.Fatalf("secret code leaked into webhook message: %s", gchatMsgs[0])
	}
	if len(slackMsgs) != 0 {
		t.Fatalf("expected 0 slack messages while failing, got %d", len(slackMsgs))
	}
	mu.Unlock()

	// Verify skipped rows for 7 and 30 on googlechat-main
	var skippedCnt int
	if err := database.SQL().QueryRow(`SELECT COUNT(*) FROM notification_log WHERE destination_id = 'googlechat-main' AND status = 'skipped'`).Scan(&skippedCnt); err != nil {
		t.Fatal(err)
	}
	if skippedCnt != 2 {
		t.Fatalf("skippedCnt = %d, want 2 (thresholds 7 and 30)", skippedCnt)
	}

	// 2. Duplicate suppression: running again does NOT resend to gchat
	if err := svc.RunDueChecks(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(gchatMsgs) != 1 {
		t.Fatalf("duplicate notification sent to gchat: count=%d", len(gchatMsgs))
	}
	mu.Unlock()

	// 3. Exhaust 3 automatic retries for Slack -> becomes 'failed'
	fc.Advance(2 * time.Minute) // retry 1 (after 60s)
	_ = svc.RunDueChecks(ctx)
	fc.Advance(6 * time.Minute) // retry 2 (after 300s)
	_ = svc.RunDueChecks(ctx)
	fc.Advance(35 * time.Minute) // retry 3 (after 1800s) -> exceeds len(RetryDelaysSec)=3 -> failed
	_ = svc.RunDueChecks(ctx)

	hasFailed, err := svc.HasFailedNotifications(ctx)
	if err != nil || !hasFailed {
		t.Fatalf("expected HasFailedNotifications=true after exhausting retries, got (%v, %v)", hasFailed, err)
	}

	// 4. Slack recovers -> ManualRetry succeeds and clears failed status
	slackFail.Store(false)
	retried, err := svc.ManualRetry(ctx, "slack-main")
	if err != nil || retried != 1 {
		t.Fatalf("ManualRetry = (%d, %v), want (1, nil)", retried, err)
	}
	hasFailed, _ = svc.HasFailedNotifications(ctx)
	if hasFailed {
		t.Fatal("expected failed notifications to be cleared after manual retry")
	}

	// 5. Updating expires_at creates a new notification key and sends again
	newExp := "2026-12-20" // 7 days from 2026-12-13
	if _, err := repository.UpdateVoucher(ctx, v.ID, repo.UpdateVoucherInput{
		Issuer:    v.Issuer,
		Title:     v.Title,
		Kind:      v.Kind,
		Unit:      v.Unit,
		ExpiresAt: &newExp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunDueChecks(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(gchatMsgs) != 2 {
		t.Fatalf("expected re-notification after expires_at edit, gchatMsgs=%d", len(gchatMsgs))
	}
	mu.Unlock()

	// 6. Test send does NOT insert into notification_log
	var logCountBefore int
	_ = database.SQL().QueryRow(`SELECT COUNT(*) FROM notification_log`).Scan(&logCountBefore)
	if err := svc.SendTest(ctx, "googlechat-main"); err != nil {
		t.Fatalf("SendTest failed: %v", err)
	}
	var logCountAfter int
	_ = database.SQL().QueryRow(`SELECT COUNT(*) FROM notification_log`).Scan(&logCountAfter)
	if logCountBefore != logCountAfter {
		t.Fatalf("SendTest must not write to notification_log: before=%d after=%d", logCountBefore, logCountAfter)
	}

	// 7. Destinations status masks URLs
	statuses, err := svc.ListDestinationStatuses(ctx)
	if err != nil || len(statuses) != 2 {
		t.Fatalf("ListDestinationStatuses = (%+v, %v)", statuses, err)
	}
	if statuses[0].SentCount == 0 || !statuses[0].Configured {
		t.Fatalf("unexpected gchat status: %+v", statuses[0])
	}
}
