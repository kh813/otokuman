package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
	"otokuman/internal/logging"
)

const maxConcurrentDestinations = 4

type DestinationStatus struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	Env          string `json:"env"`
	Enabled      bool   `json:"enabled"`
	Configured   bool   `json:"configured"`
	Source       string `json:"source"` // "env", "db", or ""
	HasDBURL     bool   `json:"has_db_url"`
	MaskedURL    string `json:"masked_url"`
	SentCount    int    `json:"sent_count"`
	PendingCount int    `json:"pending_count"`
	FailedCount  int    `json:"failed_count"`
	LastError    string `json:"last_error,omitempty"`
}

// Service coordinates expiry notifications, per-destination state, retries, test sends, and scheduling.
type Service struct {
	cfg    *config.Config
	db     *db.DB
	sender Sender
	clk    clock.Clock
	logger *logging.Logger

	runMu sync.Mutex
}

func NewService(cfg *config.Config, database *db.DB, sender Sender, clk clock.Clock, logger *logging.Logger) *Service {
	if clk == nil {
		clk = clock.NewReal()
	}
	if sender == nil {
		sender = NewWebhookSender(cfg.Notify.RequestTimeoutSec)
	}
	return &Service{
		cfg:    cfg,
		db:     database,
		sender: sender,
		clk:    clk,
		logger: logger,
	}
}

// SendPlainToAllEnabled broadcasts an operational message (such as update result) to all enabled destinations.
// Failure of any destination never affects others.
func (s *Service) SendPlainToAllEnabled(ctx context.Context, text string) map[string]error {
	results := make(map[string]error)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentDestinations)

	for _, dest := range s.cfg.Notify.Destinations {
		if !dest.Enabled {
			continue
		}
		if rawURL, _ := s.resolveDestinationURL(ctx, dest); rawURL == "" {
			continue
		}
		d := dest
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			err := s.sendToDestination(ctx, d, text)
			mu.Lock()
			results[d.ID] = err
			mu.Unlock()
		}()
	}
	wg.Wait()
	return results
}

// RunDueChecks scans eligible vouchers and sends due notifications (including startup catch-up)
// and processes any pending retries that are ready.
func (s *Service) RunDueChecks(ctx context.Context) error {
	if !s.cfg.Notify.Enabled {
		return nil
	}
	s.runMu.Lock()
	defer s.runMu.Unlock()

	if err := s.runNewNotificationsLocked(ctx); err != nil {
		return err
	}
	return s.processRetriesLocked(ctx)
}

// RunIfScheduled checks whether current JST time has reached notify.time and runs checks/retries.
func (s *Service) RunIfScheduled(ctx context.Context) error {
	if !s.cfg.Notify.Enabled {
		return nil
	}
	s.runMu.Lock()
	defer s.runMu.Unlock()

	now := s.clk.Now()
	schedHHMM := s.cfg.Notify.Time
	curHHMM := now.Format("15:04")
	if curHHMM >= schedHHMM {
		if err := s.runNewNotificationsLocked(ctx); err != nil {
			return err
		}
	}
	return s.processRetriesLocked(ctx)
}

// StartScheduler launches the in-process notification scheduler goroutine (spec section 8.3).
func (s *Service) StartScheduler(ctx context.Context) {
	// Catch-up on startup
	_ = s.RunIfScheduled(ctx)

	ticker := time.NewTicker(30 * time.Second)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = s.RunIfScheduled(ctx)
			}
		}
	}()
}

func (s *Service) runNewNotificationsLocked(ctx context.Context) error {
	thresholds := append([]int(nil), s.cfg.Notify.DaysBefore...)
	if len(thresholds) == 0 {
		return nil
	}
	sort.Ints(thresholds) // ascending e.g. [0, 1, 3, 7, 30]

	today := s.clk.Today()
	nowStr := s.clk.NowRFC3339()

	// Load active vouchers with remaining > 0 and non-empty expires_at
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT id, issuer, title, remaining_amount, unit, expires_at
		FROM vouchers
		WHERE deleted_at IS NULL
		  AND closed_at IS NULL
		  AND remaining_amount > 0
		  AND expires_at IS NOT NULL
		  AND expires_at != ''
		ORDER BY expires_at ASC, id ASC
	`)
	if err != nil {
		return fmt.Errorf("通知対象券の取得に失敗しました: %w", err)
	}

	type candidate struct {
		id        int64
		issuer    string
		title     string
		remaining int64
		unit      string
		expiresAt string
		daysLeft  int
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.issuer, &c.title, &c.remaining, &c.unit, &c.expiresAt); err != nil {
			rows.Close()
			return err
		}
		dl, err := clock.DaysUntil(today, c.expiresAt)
		if err != nil || dl < 0 {
			continue // already expired before today -> do not notify
		}
		c.daysLeft = dl
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(candidates) == 0 {
		return nil
	}

	// Build per-destination batches independently
	type destBatch struct {
		dest    config.NotifyDestination
		items   []ExpiryItem
		skipped []ExpiryItem
	}
	var batches []destBatch

	for _, dest := range s.cfg.Notify.Destinations {
		if !dest.Enabled {
			continue
		}
		var b destBatch
		b.dest = dest
		for _, c := range candidates {
			// Find all thresholds reached (d >= daysLeft)
			var reached []int
			for _, d := range thresholds {
				if d >= c.daysLeft {
					reached = append(reached, d)
				}
			}
			if len(reached) == 0 {
				continue
			}

			// Filter out already recorded (voucher_id, dest.ID, d, expires_at)
			var unrecorded []int
			for _, d := range reached {
				exists, err := s.logExists(ctx, c.id, dest.ID, d, c.expiresAt)
				if err != nil {
					return err
				}
				if !exists {
					unrecorded = append(unrecorded, d)
				}
			}
			if len(unrecorded) == 0 {
				continue
			}

			// Spec 8.3: smallest unrecorded threshold is sent; larger crossed thresholds are marked 'skipped'
			sort.Ints(unrecorded)
			chosen := unrecorded[0]
			b.items = append(b.items, ExpiryItem{
				VoucherID:       c.id,
				Issuer:          c.issuer,
				Title:           c.title,
				RemainingAmount: c.remaining,
				Unit:            c.unit,
				ExpiresAt:       c.expiresAt,
				DaysLeft:        c.daysLeft,
				Threshold:       chosen,
			})
			for _, skipD := range unrecorded[1:] {
				b.skipped = append(b.skipped, ExpiryItem{
					VoucherID: c.id,
					ExpiresAt: c.expiresAt,
					Threshold: skipD,
				})
			}
		}
		if len(b.items) > 0 || len(b.skipped) > 0 {
			batches = append(batches, b)
		}
	}

	// Record skipped thresholds first
	for _, b := range batches {
		if len(b.skipped) == 0 {
			continue
		}
		err := s.db.WithTx(ctx, func(tx *sql.Tx) error {
			for _, sk := range b.skipped {
				_, err := tx.ExecContext(ctx, `
					INSERT OR IGNORE INTO notification_log (
						voucher_id, destination_id, days_before, expires_at,
						status, attempt_count, created_at, updated_at
					) VALUES (?, ?, ?, ?, 'skipped', 0, ?, ?)
				`, sk.VoucherID, b.dest.ID, sk.Threshold, sk.ExpiresAt, nowStr, nowStr)
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	// Deliver each destination independently with bounded concurrency (spec 8.5)
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentDestinations)

	for _, batch := range batches {
		if len(batch.items) == 0 {
			continue
		}
		b := batch
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			s.deliverBatch(ctx, b.dest, b.items, 1)
		}()
	}
	wg.Wait()
	return nil
}

func (s *Service) deliverBatch(ctx context.Context, dest config.NotifyDestination, items []ExpiryItem, attempt int) {
	text := FormatExpiryMessage(items, s.cfg.Server.PublicURL)
	sendErr := s.sendToDestination(ctx, dest, text)

	now := s.clk.Now()
	nowStr := now.Format(time.RFC3339)

	var status string
	var nextAttempt *string
	var sentAt *string
	var lastErr *string

	if sendErr == nil {
		status = "sent"
		sentAt = &nowStr
		if s.logger != nil {
			s.logger.Info("notify", "期限通知を送信しました", map[string]any{
				"destination_id": dest.ID,
				"count":          len(items),
			})
		}
	} else {
		sanitizedErr := logging.SanitizeString(sendErr.Error())
		lastErr = &sanitizedErr
		delays := s.cfg.Notify.RetryDelaysSec
		if attempt <= len(delays) {
			status = "pending"
			next := now.Add(time.Duration(delays[attempt-1]) * time.Second).Format(time.RFC3339)
			nextAttempt = &next
		} else {
			status = "failed"
		}
		if s.logger != nil {
			s.logger.Warn("notify", "期限通知の送信に失敗しました", map[string]any{
				"destination_id": dest.ID,
				"attempt":        attempt,
				"status":         status,
				"error":          sanitizedErr,
			})
		}
	}

	_ = s.db.WithTx(ctx, func(tx *sql.Tx) error {
		for _, it := range items {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO notification_log (
					voucher_id, destination_id, days_before, expires_at,
					status, attempt_count, next_attempt_at, sent_at, last_error,
					created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(voucher_id, destination_id, days_before, expires_at) DO UPDATE SET
					status = excluded.status,
					attempt_count = excluded.attempt_count,
					next_attempt_at = excluded.next_attempt_at,
					sent_at = excluded.sent_at,
					last_error = excluded.last_error,
					updated_at = excluded.updated_at
			`, it.VoucherID, dest.ID, it.Threshold, it.ExpiresAt,
				status, attempt, nextAttempt, sentAt, lastErr, nowStr, nowStr)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) processRetriesLocked(ctx context.Context) error {
	nowStr := s.clk.NowRFC3339()
	today := s.clk.Today()

	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT n.voucher_id, n.destination_id, n.days_before, n.expires_at, n.attempt_count,
		       v.issuer, v.title, v.remaining_amount, v.unit
		FROM notification_log n
		JOIN vouchers v ON v.id = n.voucher_id
		WHERE n.status = 'pending'
		  AND n.next_attempt_at IS NOT NULL
		  AND n.next_attempt_at <= ?
		  AND v.deleted_at IS NULL
		  AND v.closed_at IS NULL
		  AND v.remaining_amount > 0
		ORDER BY n.destination_id ASC, n.expires_at ASC
	`, nowStr)
	if err != nil {
		return err
	}

	type retryGroup struct {
		items      []ExpiryItem
		maxAttempt int
	}
	groups := make(map[string]*retryGroup)
	for rows.Next() {
		var vid, rem int64
		var destID, expAt, issuer, title, unit string
		var daysBefore, attempts int
		if err := rows.Scan(&vid, &destID, &daysBefore, &expAt, &attempts, &issuer, &title, &rem, &unit); err != nil {
			rows.Close()
			return err
		}
		dl, _ := clock.DaysUntil(today, expAt)
		if dl < 0 {
			dl = 0
		}
		g, ok := groups[destID]
		if !ok {
			g = &retryGroup{}
			groups[destID] = g
		}
		g.items = append(g.items, ExpiryItem{
			VoucherID:       vid,
			Issuer:          issuer,
			Title:           title,
			RemainingAmount: rem,
			Unit:            unit,
			ExpiresAt:       expAt,
			DaysLeft:        dl,
			Threshold:       daysBefore,
		})
		if attempts > g.maxAttempt {
			g.maxAttempt = attempts
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	destMap := s.destinationMap()
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentDestinations)
	for destID, g := range groups {
		dest, ok := destMap[destID]
		if !ok || !dest.Enabled {
			continue
		}
		d := dest
		grp := g
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			s.deliverBatch(ctx, d, grp.items, grp.maxAttempt+1)
		}()
	}
	wg.Wait()
	return nil
}

// ManualRetry retries all failed/pending notifications for a specific destination immediately.
func (s *Service) ManualRetry(ctx context.Context, destID string) (int, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()

	dest, ok := s.destinationMap()[destID]
	if !ok {
		return 0, fmt.Errorf("送信先 %q が見つかりません", destID)
	}
	if !dest.Enabled {
		return 0, fmt.Errorf("送信先 %q は無効化されています", destID)
	}

	today := s.clk.Today()
	rows, err := s.db.SQL().QueryContext(ctx, `
		SELECT n.voucher_id, n.days_before, n.expires_at,
		       v.issuer, v.title, v.remaining_amount, v.unit
		FROM notification_log n
		JOIN vouchers v ON v.id = n.voucher_id
		WHERE n.destination_id = ?
		  AND n.status IN ('failed', 'pending')
		  AND v.deleted_at IS NULL
		  AND v.closed_at IS NULL
		  AND v.remaining_amount > 0
		ORDER BY n.expires_at ASC
	`, destID)
	if err != nil {
		return 0, err
	}
	var items []ExpiryItem
	for rows.Next() {
		var vid, rem int64
		var daysBefore int
		var expAt, issuer, title, unit string
		if err := rows.Scan(&vid, &daysBefore, &expAt, &issuer, &title, &rem, &unit); err != nil {
			rows.Close()
			return 0, err
		}
		dl, _ := clock.DaysUntil(today, expAt)
		if dl < 0 {
			dl = 0
		}
		items = append(items, ExpiryItem{
			VoucherID:       vid,
			Issuer:          issuer,
			Title:           title,
			RemainingAmount: rem,
			Unit:            unit,
			ExpiresAt:       expAt,
			DaysLeft:        dl,
			Threshold:       daysBefore,
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(items) == 0 {
		return 0, nil
	}

	// Send immediately; record final state
	text := FormatExpiryMessage(items, s.cfg.Server.PublicURL)
	sendErr := s.sendToDestination(ctx, dest, text)
	nowStr := s.clk.NowRFC3339()

	status := "sent"
	var sentAt, lastErr *string
	if sendErr == nil {
		sentAt = &nowStr
	} else {
		status = "failed"
		se := logging.SanitizeString(sendErr.Error())
		lastErr = &se
	}

	_ = s.db.WithTx(ctx, func(tx *sql.Tx) error {
		for _, it := range items {
			_, err := tx.ExecContext(ctx, `
				UPDATE notification_log
				SET status = ?, attempt_count = attempt_count + 1, next_attempt_at = NULL,
				    sent_at = COALESCE(?, sent_at), last_error = ?, updated_at = ?
				WHERE voucher_id = ? AND destination_id = ? AND days_before = ? AND expires_at = ?
			`, status, sentAt, lastErr, nowStr, it.VoucherID, destID, it.Threshold, it.ExpiresAt)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return len(items), sendErr
}

// SendTest sends a clearly-marked test notification to a single destination without writing to notification_log.
func (s *Service) SendTest(ctx context.Context, destID string) error {
	dest, ok := s.destinationMap()[destID]
	if !ok {
		return fmt.Errorf("送信先 %q が見つかりません", destID)
	}
	return s.sendToDestination(ctx, dest, FormatTestMessage(dest.ID))
}

func (s *Service) lookupDBURL(ctx context.Context, destID string) string {
	if s.db == nil || s.db.SQL() == nil {
		return ""
	}
	var raw string
	err := s.db.SQL().QueryRowContext(ctx, `SELECT webhook_url FROM notify_destination_secrets WHERE destination_id = ?`, destID).Scan(&raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(raw)
}

// resolveDestinationURL returns the active Webhook URL and its source ("env", "db", or "").
// Environment variables always take precedence over DB-stored URLs.
func (s *Service) resolveDestinationURL(ctx context.Context, dest config.NotifyDestination) (string, string) {
	if envURL := strings.TrimSpace(s.sender.LookupURL(dest.Env)); envURL != "" {
		return envURL, "env"
	}
	if dbURL := s.lookupDBURL(ctx, dest.ID); dbURL != "" {
		return dbURL, "db"
	}
	return "", ""
}

func (s *Service) sendToDestination(ctx context.Context, dest config.NotifyDestination, text string) error {
	rawURL, src := s.resolveDestinationURL(ctx, dest)
	if src == "db" {
		if us, ok := s.sender.(URLSender); ok {
			return us.SendToURL(ctx, dest.Type, rawURL, text)
		}
	}
	if src == "" {
		return fmt.Errorf("送信先 %q の Webhook URL が設定されていません（設定画面または環境変数 %s で設定してください）", dest.ID, dest.Env)
	}
	return s.sender.Send(ctx, dest, text)
}

// SetDestinationURL validates and stores (or deletes when empty) a destination's Webhook URL in SQLite DB.
// The raw URL is never written to logs.
func (s *Service) SetDestinationURL(ctx context.Context, destID, rawURL string) (DestinationStatus, error) {
	destID = strings.TrimSpace(destID)
	dest, ok := s.destinationMap()[destID]
	if !ok {
		return DestinationStatus{}, fmt.Errorf("送信先 %q が見つかりません", destID)
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return s.DeleteDestinationURL(ctx, destID)
	}
	// Allow bypassing host validation only when the underlying WebhookSender is configured for tests.
	skipHost := false
	if ws, ok := s.sender.(*WebhookSender); ok && ws.skipHostValidation {
		skipHost = true
	}
	if !skipHost {
		if err := ValidateWebhookURL(dest.Type, rawURL); err != nil {
			return DestinationStatus{}, err
		}
	}

	nowStr := s.clk.NowRFC3339()
	if err := s.db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO notify_destination_secrets (destination_id, webhook_url, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(destination_id) DO UPDATE SET webhook_url = excluded.webhook_url, updated_at = excluded.updated_at
		`, destID, rawURL, nowStr)
		return err
	}); err != nil {
		return DestinationStatus{}, fmt.Errorf("Webhook URL の保存に失敗しました: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("notify", "webhook_url_updated", map[string]any{
			"destination_id": destID,
			"masked_url":     MaskWebhookURL(rawURL),
		})
	}
	return s.getDestinationStatus(ctx, dest), nil
}

// DeleteDestinationURL removes the DB-stored Webhook URL for the given destination.
func (s *Service) DeleteDestinationURL(ctx context.Context, destID string) (DestinationStatus, error) {
	destID = strings.TrimSpace(destID)
	dest, ok := s.destinationMap()[destID]
	if !ok {
		return DestinationStatus{}, fmt.Errorf("送信先 %q が見つかりません", destID)
	}
	if err := s.db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM notify_destination_secrets WHERE destination_id = ?`, destID)
		return err
	}); err != nil {
		return DestinationStatus{}, fmt.Errorf("Webhook URL の削除に失敗しました: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("notify", "webhook_url_deleted", map[string]any{
			"destination_id": destID,
		})
	}
	return s.getDestinationStatus(ctx, dest), nil
}

func (s *Service) getDestinationStatus(ctx context.Context, d config.NotifyDestination) DestinationStatus {
	rawURL, src := s.resolveDestinationURL(ctx, d)
	hasDB := s.lookupDBURL(ctx, d.ID) != ""
	st := DestinationStatus{
		ID:         d.ID,
		Type:       d.Type,
		Env:        d.Env,
		Enabled:    d.Enabled,
		Configured: rawURL != "",
		Source:     src,
		HasDBURL:   hasDB,
		MaskedURL:  MaskWebhookURL(rawURL),
	}
	_ = s.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_log WHERE destination_id = ? AND status = 'sent'`, d.ID).Scan(&st.SentCount)
	_ = s.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_log WHERE destination_id = ? AND status = 'pending'`, d.ID).Scan(&st.PendingCount)
	_ = s.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_log WHERE destination_id = ? AND status = 'failed'`, d.ID).Scan(&st.FailedCount)
	var lastErr sql.NullString
	_ = s.db.SQL().QueryRowContext(ctx, `
		SELECT last_error FROM notification_log
		WHERE destination_id = ? AND last_error IS NOT NULL AND last_error != ''
		ORDER BY updated_at DESC LIMIT 1
	`, d.ID).Scan(&lastErr)
	if lastErr.Valid {
		st.LastError = lastErr.String
	}
	return st
}

func (s *Service) ListDestinationStatuses(ctx context.Context) ([]DestinationStatus, error) {
	out := make([]DestinationStatus, 0, len(s.cfg.Notify.Destinations))
	for _, d := range s.cfg.Notify.Destinations {
		out = append(out, s.getDestinationStatus(ctx, d))
	}
	return out, nil
}

func (s *Service) HasFailedNotifications(ctx context.Context) (bool, error) {
	var cnt int
	err := s.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_log WHERE status = 'failed'`).Scan(&cnt)
	return cnt > 0, err
}

func (s *Service) logExists(ctx context.Context, voucherID int64, destID string, daysBefore int, expiresAt string) (bool, error) {
	var one int
	err := s.db.SQL().QueryRowContext(ctx, `
		SELECT 1 FROM notification_log
		WHERE voucher_id = ? AND destination_id = ? AND days_before = ? AND expires_at = ?
	`, voucherID, destID, daysBefore, expiresAt).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) destinationMap() map[string]config.NotifyDestination {
	m := make(map[string]config.NotifyDestination, len(s.cfg.Notify.Destinations))
	for _, d := range s.cfg.Notify.Destinations {
		m[d.ID] = d
	}
	return m
}

// --- HTTP Handlers (implementing api.NotifyHandler) ---

func (s *Service) HandleListDestinations(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListDestinationStatuses(r.Context())
	if err != nil {
		writeNotifyError(w, http.StatusInternalServerError, "送信先一覧の取得に失敗しました。")
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{"destinations": list})
}

func (s *Service) HandleUpdateDestinationURL(w http.ResponseWriter, r *http.Request) {
	destID := strings.TrimSpace(r.PathValue("id"))
	if destID == "" {
		writeNotifyError(w, http.StatusBadRequest, "送信先 ID を指定してください。")
		return
	}
	var body struct {
		WebhookURL string `json:"webhook_url"`
	}
	if err := decodeNotifyJSON(r, &body); err != nil {
		writeNotifyError(w, http.StatusBadRequest, "リクエスト形式が不正です。")
		return
	}
	st, err := s.SetDestinationURL(r.Context(), destID, body.WebhookURL)
	if err != nil {
		writeNotifyError(w, http.StatusBadRequest, err.Error())
		return
	}
	msg := "Webhook URL を保存しました。"
	if strings.TrimSpace(body.WebhookURL) == "" {
		msg = "保存済みの Webhook URL を削除しました。"
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"destination": st,
		"message":     msg,
	})
}

func (s *Service) HandleDeleteDestinationURL(w http.ResponseWriter, r *http.Request) {
	destID := strings.TrimSpace(r.PathValue("id"))
	if destID == "" {
		writeNotifyError(w, http.StatusBadRequest, "送信先 ID を指定してください。")
		return
	}
	st, err := s.DeleteDestinationURL(r.Context(), destID)
	if err != nil {
		writeNotifyError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"destination": st,
		"message":     "保存済みの Webhook URL を削除しました。",
	})
}

func (s *Service) HandleTestSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DestinationID string `json:"destination_id"`
	}
	if err := decodeNotifyJSON(r, &body); err != nil || strings.TrimSpace(body.DestinationID) == "" {
		writeNotifyError(w, http.StatusBadRequest, "送信先 (destination_id) を指定してください。")
		return
	}
	if err := s.SendTest(r.Context(), strings.TrimSpace(body.DestinationID)); err != nil {
		writeNotifyError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"destination_id": body.DestinationID,
		"message":        "テスト通知を送信しました。",
	})
}

func (s *Service) HandleRetry(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DestinationID string `json:"destination_id"`
	}
	if err := decodeNotifyJSON(r, &body); err != nil || strings.TrimSpace(body.DestinationID) == "" {
		writeNotifyError(w, http.StatusBadRequest, "送信先 (destination_id) を指定してください。")
		return
	}
	count, err := s.ManualRetry(r.Context(), strings.TrimSpace(body.DestinationID))
	if err != nil {
		writeNotifyError(w, http.StatusBadGateway, fmt.Sprintf("再送に失敗しました: %s", err.Error()))
		return
	}
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"destination_id": body.DestinationID,
		"retried_count":  count,
		"message":        fmt.Sprintf("%d件の通知を再送しました。", count),
	})
}

func decodeNotifyJSON(r *http.Request, dst any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func writeNotifyJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeNotifyError(w http.ResponseWriter, status int, msg string) {
	writeNotifyJSON(w, status, map[string]any{"error": msg})
}
