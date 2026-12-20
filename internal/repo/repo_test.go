package repo

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/db"
	"otokuman/internal/domain"
)

func setupTestRepo(t *testing.T) (*Repository, *clock.FixedClock) {
	t.Helper()
	tmp := t.TempDir()
	d, err := db.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	fc := clock.NewFixed(time.Date(2026, 12, 13, 10, 0, 0, 0, clock.JST()))
	if _, _, err := d.Migrate(context.Background(), "", fc); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return New(d, fc), fc
}

func sptr(s string) *string { return &s }
func i64ptr(i int64) *int64 { return &i }

func TestSplitUsageCancelAdjustCloseAndIntegrity(t *testing.T) {
	ctx := context.Background()
	r, _ := setupTestRepo(t)

	// Acceptance criterion #2: 10000pt used in 3000 / 5000 / 2000
	v, err := r.CreateVoucher(ctx, CreateVoucherInput{
		Issuer:        "テスト株主優待",
		Title:         "優待ポイント",
		CategoryID:    i64ptr(1),
		Kind:          domain.KindPoints,
		InitialAmount: 10000,
		Unit:          "pt",
		ExpiresAt:     sptr("2027-03-31"),
	})
	if err != nil {
		t.Fatalf("CreateVoucher: %v", err)
	}
	if v.RemainingAmount != 10000 || v.Status != domain.StatusAvailable {
		t.Fatalf("unexpected initial voucher: %+v", v)
	}

	// Step 1: use 3000
	u1, v, err := r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryUse, Amount: 3000, Note: "ランチ"})
	if err != nil {
		t.Fatalf("use 3000: %v", err)
	}
	if v.RemainingAmount != 7000 || v.Status != domain.StatusPartiallyUsed {
		t.Fatalf("after 3000: rem=%d status=%s", v.RemainingAmount, v.Status)
	}

	// Step 2: use 5000
	_, v, err = r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryUse, Amount: 5000, Note: "ディナー"})
	if err != nil {
		t.Fatalf("use 5000: %v", err)
	}
	if v.RemainingAmount != 2000 || v.Status != domain.StatusPartiallyUsed {
		t.Fatalf("after 5000: rem=%d status=%s", v.RemainingAmount, v.Status)
	}

	// Acceptance criterion #3: over-balance usage must be rejected
	_, _, err = r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryUse, Amount: 2500})
	if !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("expected ErrInsufficientFunds, got %v", err)
	}

	// Step 3: use remaining 2000 with explicit usage date -> status becomes closed (利用完了)
	u3, v, err := r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryUse, Amount: 2000, UsedAt: "2026-12-12"})
	if err != nil {
		t.Fatalf("use 2000: %v", err)
	}
	if u3.UsedAt != "2026-12-12" {
		t.Fatalf("u3.UsedAt = %q, want 2026-12-12", u3.UsedAt)
	}
	if v.RemainingAmount != 0 || v.Status != domain.StatusClosed || v.StatusLabel != "利用完了" {
		t.Fatalf("after 2000: rem=%d status=%s label=%s", v.RemainingAmount, v.Status, v.StatusLabel)
	}

	// Counts reflect completed voucher even when filtering by active
	activeItems, counts, err := r.ListVouchersWithCounts(ctx, ListVouchersFilter{Status: "active"})
	if err != nil {
		t.Fatalf("ListVouchersWithCounts: %v", err)
	}
	if len(activeItems) != 0 || counts.Active != 0 || counts.Closed != 1 || counts.All != 1 {
		t.Fatalf("unexpected counts after completion: active=%d counts=%+v", len(activeItems), counts)
	}

	// Invalid usage date must be rejected
	_, _, err = r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryUse, Amount: 1, UsedAt: "2026-02-30"})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid used_at, got %v", err)
	}

	logs, err := r.ListUsageLogs(ctx, &v.ID, 50)
	if err != nil || len(logs) != 3 {
		t.Fatalf("logs len = %d, err = %v", len(logs), err)
	}

	// Cancel u1 (+3000) -> remaining returns to 3000
	_, v, err = r.CancelUsage(ctx, u1.ID, "誤登録取消")
	if err != nil {
		t.Fatalf("CancelUsage: %v", err)
	}
	if v.RemainingAmount != 3000 || v.Status != domain.StatusPartiallyUsed {
		t.Fatalf("after cancel: rem=%d status=%s", v.RemainingAmount, v.Status)
	}

	// Double cancel must be rejected
	_, _, err = r.CancelUsage(ctx, u1.ID, "二重取消")
	if !errors.Is(err, domain.ErrAlreadyCanceled) {
		t.Fatalf("expected ErrAlreadyCanceled, got %v", err)
	}

	// Adjust requires a note
	_, _, err = r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryAdjust, Amount: -500})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for adjust without note, got %v", err)
	}
	// Adjust that goes negative must be rejected
	_, _, err = r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryAdjust, Amount: -4000, Note: "過大減額"})
	if !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("expected ErrInsufficientFunds for negative adjust, got %v", err)
	}
	// Valid adjust
	_, v, err = r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryAdjust, Amount: -500, Note: "端数調整"})
	if err != nil || v.RemainingAmount != 2500 {
		t.Fatalf("valid adjust failed: rem=%d err=%v", v.RemainingAmount, err)
	}

	// Manual close (abandoned) and reopen
	v, err = r.CloseVoucher(ctx, v.ID, domain.CloseAbandoned)
	if err != nil || v.Status != domain.StatusClosed || v.StatusLabel != "放棄" {
		t.Fatalf("CloseVoucher abandoned failed: %+v err=%v", v, err)
	}
	v, err = r.ReopenVoucher(ctx, v.ID)
	if err != nil || v.Status != domain.StatusPartiallyUsed {
		t.Fatalf("ReopenVoucher failed: %+v err=%v", v, err)
	}

	// VerifyIntegrity passes
	checked, issues, err := r.VerifyIntegrity(ctx)
	if err != nil || checked != 1 || len(issues) != 0 {
		t.Fatalf("VerifyIntegrity = (%d, %+v, %v), want clean", checked, issues, err)
	}

	// Tamper remaining_amount directly in DB to verify VerifyIntegrity detects discrepancy
	if _, err := r.DB().SQL().Exec(`UPDATE vouchers SET remaining_amount = 9999 WHERE id = ?`, v.ID); err != nil {
		t.Fatal(err)
	}
	_, issues, err = r.VerifyIntegrity(ctx)
	if err != nil || len(issues) != 1 || issues[0].ExpectedRemaining != 2500 || issues[0].ActualRemaining != 9999 {
		t.Fatalf("expected integrity issue detecting mismatch, got %+v err=%v", issues, err)
	}
}

func TestSearchFilterSortAndSoftDelete(t *testing.T) {
	ctx := context.Background()
	r, _ := setupTestRepo(t)

	v1, err := r.CreateVoucher(ctx, CreateVoucherInput{
		Issuer:        "すかいらーく",
		Title:         "食事優待カード",
		CategoryID:    i64ptr(1),
		Kind:          domain.KindAmount,
		InitialAmount: 5000,
		Unit:          "円",
		ExpiresAt:     sptr("2026-12-20"),
		Memo:          sptr("ガストで使える"),
	})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := r.CreateVoucher(ctx, CreateVoucherInput{
		Issuer:        "JR東日本",
		Title:         "株主優待割引券",
		CategoryID:    i64ptr(2),
		Kind:          domain.KindTicket,
		InitialAmount: 3,
		Unit:          "枚",
		ExpiresAt:     sptr("2027-06-30"),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.CreateVoucher(ctx, CreateVoucherInput{
		Issuer:        "イオン",
		Title:         "オーナーズポイント",
		CategoryID:    i64ptr(3),
		Kind:          domain.KindPoints,
		InitialAmount: 12000,
		Unit:          "pt",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Default sort (expires ASC, NULL last)
	list, err := r.ListVouchers(ctx, ListVouchersFilter{})
	if err != nil || len(list) != 3 {
		t.Fatalf("list len=%d err=%v", len(list), err)
	}
	if list[0].ID != v1.ID || list[1].ID != v2.ID {
		t.Fatalf("unexpected expires sort order: %d, %d, %d", list[0].ID, list[1].ID, list[2].ID)
	}

	// Expiring within 14 days
	within := 14
	expList, err := r.ListVouchers(ctx, ListVouchersFilter{ExpiringWithin: &within})
	if err != nil || len(expList) != 1 || expList[0].ID != v1.ID {
		t.Fatalf("expiring filter mismatch: %+v err=%v", expList, err)
	}

	// Keyword search in memo
	qList, err := r.ListVouchers(ctx, ListVouchersFilter{Query: "ガスト"})
	if err != nil || len(qList) != 1 || qList[0].ID != v1.ID {
		t.Fatalf("keyword search mismatch: %+v err=%v", qList, err)
	}

	// Sort by remaining DESC
	remList, err := r.ListVouchers(ctx, ListVouchersFilter{Sort: "remaining"})
	if err != nil || remList[0].RemainingAmount != 12000 {
		t.Fatalf("remaining sort mismatch: %+v", remList)
	}

	// Soft delete hides from normal list but keeps row in DB
	if err := r.SoftDeleteVoucher(ctx, v2.ID); err != nil {
		t.Fatal(err)
	}
	afterDel, err := r.ListVouchers(ctx, ListVouchersFilter{})
	if err != nil || len(afterDel) != 2 {
		t.Fatalf("after soft delete len=%d, want 2", len(afterDel))
	}
	deletedV, err := r.GetVoucher(ctx, v2.ID)
	if err != nil || deletedV.Status != domain.StatusDeleted {
		t.Fatalf("expected soft-deleted voucher to remain retrievable with status=deleted, got %+v err=%v", deletedV, err)
	}
}

func TestConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	r, _ := setupTestRepo(t)

	v, err := r.CreateVoucher(ctx, CreateVoucherInput{
		Issuer:        "同時テスト",
		Title:         "回数券",
		Kind:          domain.KindTicket,
		InitialAmount: 20,
		Unit:          "枚",
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := r.RecordUsage(ctx, v.ID, RecordUsageInput{EntryType: domain.EntryUse, Amount: 1})
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent RecordUsage error: %v", err)
	}

	finalV, err := r.GetVoucher(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finalV.RemainingAmount != 0 {
		t.Fatalf("final RemainingAmount = %d, want 0", finalV.RemainingAmount)
	}
	_, issues, err := r.VerifyIntegrity(ctx)
	if err != nil || len(issues) != 0 {
		t.Fatalf("VerifyIntegrity after concurrent writes failed: %+v %v", issues, err)
	}
}
