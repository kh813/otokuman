package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/db"
	"otokuman/internal/domain"
)

type Repository struct {
	db  *db.DB
	clk clock.Clock
}

func New(database *db.DB, clk clock.Clock) *Repository {
	if clk == nil {
		clk = clock.NewReal()
	}
	return &Repository{db: database, clk: clk}
}

func (r *Repository) DB() *db.DB {
	return r.db
}

// --- Categories ---

func (r *Repository) ListCategories(ctx context.Context) ([]domain.Category, error) {
	rows, err := r.db.SQL().QueryContext(ctx, `SELECT id, name, sort_order FROM categories ORDER BY sort_order ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("カテゴリ一覧の取得に失敗しました: %w", err)
	}
	defer rows.Close()

	var out []domain.Category
	for rows.Next() {
		var c domain.Category
		if err := rows.Scan(&c.ID, &c.Name, &c.SortOrder); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Repository) CreateCategory(ctx context.Context, name string, sortOrder int) (domain.Category, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Category{}, fmt.Errorf("%w: カテゴリ名は必須です", domain.ErrValidation)
	}
	var cat domain.Category
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO categories (name, sort_order) VALUES (?, ?)`, name, sortOrder)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return fmt.Errorf("%w: 同じ名前のカテゴリがすでに存在します", domain.ErrValidation)
			}
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		cat = domain.Category{ID: id, Name: name, SortOrder: sortOrder}
		return nil
	})
	return cat, err
}

func (r *Repository) UpdateCategory(ctx context.Context, id int64, name string, sortOrder int) (domain.Category, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Category{}, fmt.Errorf("%w: カテゴリ名は必須です", domain.ErrValidation)
	}
	var cat domain.Category
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE categories SET name = ?, sort_order = ? WHERE id = ?`, name, sortOrder, id)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return fmt.Errorf("%w: 同じ名前のカテゴリがすでに存在します", domain.ErrValidation)
			}
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return domain.ErrNotFound
		}
		cat = domain.Category{ID: id, Name: name, SortOrder: sortOrder}
		return nil
	})
	return cat, err
}

func (r *Repository) DeleteCategory(ctx context.Context, id int64) error {
	return r.db.WithTx(ctx, func(tx *sql.Tx) error {
		// Detach vouchers referencing this category before deletion so FK stays valid.
		if _, err := tx.ExecContext(ctx, `UPDATE vouchers SET category_id = NULL WHERE category_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM categories WHERE id = ?`, id)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// --- Vouchers ---

type CreateVoucherInput struct {
	Issuer        string             `json:"issuer"`
	Title         string             `json:"title"`
	CategoryID    *int64             `json:"category_id"`
	Kind          domain.VoucherKind `json:"kind"`
	InitialAmount int64              `json:"initial_amount"`
	Unit          string             `json:"unit"`
	ValidFrom     *string            `json:"valid_from"`
	ExpiresAt     *string            `json:"expires_at"`
	Code          *string            `json:"code"`
	CodeFormat    *string            `json:"code_format"`
	Conditions    *string            `json:"conditions"`
	Memo          *string            `json:"memo"`
	ImageIDs      []int64            `json:"image_ids"`
}

type UpdateVoucherInput struct {
	Issuer     string             `json:"issuer"`
	Title      string             `json:"title"`
	CategoryID *int64             `json:"category_id"`
	Kind       domain.VoucherKind `json:"kind"`
	Unit       string             `json:"unit"`
	ValidFrom  *string            `json:"valid_from"`
	ExpiresAt  *string            `json:"expires_at"`
	Code       *string            `json:"code"`
	CodeFormat *string            `json:"code_format"`
	Conditions *string            `json:"conditions"`
	Memo       *string            `json:"memo"`
}

type ListVouchersFilter struct {
	Status          string // available | partially_used | expired | upcoming | closed | deleted | active | all
	CategoryID      *int64
	Query           string
	Sort            string // expires (default) | created | remaining | issuer
	ExpiringWithin  *int   // days; when set, filters active vouchers expiring within N days
	IncludeDeleted  bool
	ExpiringBadgeIn int // default 30
}

func validateVoucherDates(validFrom, expiresAt *string) error {
	var vf, ex string
	if validFrom != nil && strings.TrimSpace(*validFrom) != "" {
		vf = strings.TrimSpace(*validFrom)
		if _, err := clock.ParseDate(vf); err != nil {
			return fmt.Errorf("%w: 利用開始日が不正です (%s)", domain.ErrValidation, vf)
		}
	}
	if expiresAt != nil && strings.TrimSpace(*expiresAt) != "" {
		ex = strings.TrimSpace(*expiresAt)
		if _, err := clock.ParseDate(ex); err != nil {
			return fmt.Errorf("%w: 有効期限が不正です (%s)", domain.ErrValidation, ex)
		}
	}
	if vf != "" && ex != "" && vf > ex {
		return fmt.Errorf("%w: 利用開始日は有効期限以前に設定してください", domain.ErrValidation)
	}
	return nil
}

func cleanOptString(p *string) *string {
	if p == nil {
		return nil
	}
	s := strings.TrimSpace(*p)
	if s == "" {
		return nil
	}
	return &s
}

func (r *Repository) CreateVoucher(ctx context.Context, in CreateVoucherInput) (*domain.Voucher, error) {
	in.Issuer = strings.TrimSpace(in.Issuer)
	in.Title = strings.TrimSpace(in.Title)
	in.Unit = strings.TrimSpace(in.Unit)
	if in.Issuer == "" {
		return nil, fmt.Errorf("%w: 発行元は必須です", domain.ErrValidation)
	}
	if in.Title == "" {
		return nil, fmt.Errorf("%w: 券種名・内容は必須です", domain.ErrValidation)
	}
	if !in.Kind.Valid() {
		return nil, fmt.Errorf("%w: 種別 (kind) が不正です", domain.ErrValidation)
	}
	if in.InitialAmount < 0 {
		return nil, fmt.Errorf("%w: 初期残高は 0 以上の整数で指定してください", domain.ErrValidation)
	}
	if in.Unit == "" {
		switch in.Kind {
		case domain.KindTicket:
			in.Unit = "枚"
		case domain.KindPoints:
			in.Unit = "pt"
		default:
			in.Unit = "円"
		}
	}
	in.ValidFrom = cleanOptString(in.ValidFrom)
	in.ExpiresAt = cleanOptString(in.ExpiresAt)
	in.Code = cleanOptString(in.Code)
	in.CodeFormat = cleanOptString(in.CodeFormat)
	in.Conditions = cleanOptString(in.Conditions)
	in.Memo = cleanOptString(in.Memo)
	if err := validateVoucherDates(in.ValidFrom, in.ExpiresAt); err != nil {
		return nil, err
	}

	now := r.clk.NowRFC3339()
	var newID int64
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO vouchers (
				issuer, title, category_id, kind, initial_amount, remaining_amount, unit,
				valid_from, expires_at, code, code_format, conditions, memo,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			in.Issuer, in.Title, in.CategoryID, string(in.Kind),
			in.InitialAmount, in.InitialAmount, in.Unit,
			in.ValidFrom, in.ExpiresAt, in.Code, in.CodeFormat, in.Conditions, in.Memo,
			now, now,
		)
		if err != nil {
			return fmt.Errorf("券の登録に失敗しました: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		newID = id
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r.GetVoucher(ctx, newID)
}

func (r *Repository) GetVoucher(ctx context.Context, id int64) (*domain.Voucher, error) {
	row := r.db.SQL().QueryRowContext(ctx, `
		SELECT v.id, v.issuer, v.title, v.category_id, COALESCE(c.name, ''),
		       v.kind, v.initial_amount, v.remaining_amount, v.unit,
		       v.valid_from, v.expires_at, v.code, v.code_format,
		       v.conditions, v.memo, v.closed_at, v.close_reason,
		       v.deleted_at, v.created_at, v.updated_at
		FROM vouchers v
		LEFT JOIN categories c ON c.id = v.category_id
		WHERE v.id = ?
	`, id)

	v, err := scanVoucher(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	domain.DeriveStatus(v, r.clk.Today(), 30)
	return v, nil
}

func (r *Repository) UpdateVoucher(ctx context.Context, id int64, in UpdateVoucherInput) (*domain.Voucher, error) {
	in.Issuer = strings.TrimSpace(in.Issuer)
	in.Title = strings.TrimSpace(in.Title)
	in.Unit = strings.TrimSpace(in.Unit)
	if in.Issuer == "" {
		return nil, fmt.Errorf("%w: 発行元は必須です", domain.ErrValidation)
	}
	if in.Title == "" {
		return nil, fmt.Errorf("%w: 券種名・内容は必須です", domain.ErrValidation)
	}
	if !in.Kind.Valid() {
		return nil, fmt.Errorf("%w: 種別 (kind) が不正です", domain.ErrValidation)
	}
	if in.Unit == "" {
		in.Unit = "円"
	}
	in.ValidFrom = cleanOptString(in.ValidFrom)
	in.ExpiresAt = cleanOptString(in.ExpiresAt)
	in.Code = cleanOptString(in.Code)
	in.CodeFormat = cleanOptString(in.CodeFormat)
	in.Conditions = cleanOptString(in.Conditions)
	in.Memo = cleanOptString(in.Memo)
	if err := validateVoucherDates(in.ValidFrom, in.ExpiresAt); err != nil {
		return nil, err
	}

	now := r.clk.NowRFC3339()
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		var deletedAt sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT deleted_at FROM vouchers WHERE id = ?`, id).Scan(&deletedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if deletedAt.Valid && deletedAt.String != "" {
			return domain.ErrVoucherDeleted
		}

		_, err = tx.ExecContext(ctx, `
			UPDATE vouchers
			SET issuer = ?, title = ?, category_id = ?, kind = ?, unit = ?,
			    valid_from = ?, expires_at = ?, code = ?, code_format = ?,
			    conditions = ?, memo = ?, updated_at = ?
			WHERE id = ?
		`,
			in.Issuer, in.Title, in.CategoryID, string(in.Kind), in.Unit,
			in.ValidFrom, in.ExpiresAt, in.Code, in.CodeFormat,
			in.Conditions, in.Memo, now, id,
		)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.GetVoucher(ctx, id)
}

// SoftDeleteVoucher marks deleted_at; physical deletion is never performed (spec section 5.2).
func (r *Repository) SoftDeleteVoucher(ctx context.Context, id int64) error {
	now := r.clk.NowRFC3339()
	return r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE vouchers SET deleted_at = ?, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL
		`, now, now, id)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

type VoucherStatusCounts struct {
	Active int `json:"active"`
	Closed int `json:"closed"`
	All    int `json:"all"`
}

func (r *Repository) ListVouchers(ctx context.Context, f ListVouchersFilter) ([]domain.Voucher, error) {
	items, _, err := r.ListVouchersWithCounts(ctx, f)
	return items, err
}

func (r *Repository) ListVouchersWithCounts(ctx context.Context, f ListVouchersFilter) ([]domain.Voucher, VoucherStatusCounts, error) {
	where := []string{"1=1"}
	args := []any{}

	if !f.IncludeDeleted && f.Status != string(domain.StatusDeleted) {
		where = append(where, "v.deleted_at IS NULL")
	}
	if f.CategoryID != nil {
		where = append(where, "v.category_id = ?")
		args = append(args, *f.CategoryID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(v.issuer LIKE ? OR v.title LIKE ? OR COALESCE(v.memo,'') LIKE ? OR COALESCE(v.conditions,'') LIKE ?)")
		args = append(args, like, like, like, like)
	}

	var orderBy string
	switch f.Sort {
	case "created":
		orderBy = "v.created_at DESC, v.id DESC"
	case "remaining":
		orderBy = "v.remaining_amount DESC, v.id DESC"
	case "issuer":
		orderBy = "v.issuer ASC, v.title ASC, v.id ASC"
	default: // "expires"
		orderBy = "CASE WHEN v.expires_at IS NULL OR v.expires_at = '' THEN 1 ELSE 0 END ASC, v.expires_at ASC, v.id ASC"
	}

	query := fmt.Sprintf(`
		SELECT v.id, v.issuer, v.title, v.category_id, COALESCE(c.name, ''),
		       v.kind, v.initial_amount, v.remaining_amount, v.unit,
		       v.valid_from, v.expires_at, v.code, v.code_format,
		       v.conditions, v.memo, v.closed_at, v.close_reason,
		       v.deleted_at, v.created_at, v.updated_at
		FROM vouchers v
		LEFT JOIN categories c ON c.id = v.category_id
		WHERE %s
		ORDER BY %s
	`, strings.Join(where, " AND "), orderBy)

	rows, err := r.db.SQL().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, VoucherStatusCounts{}, fmt.Errorf("券一覧の取得に失敗しました: %w", err)
	}
	defer rows.Close()

	today := r.clk.Today()
	badgeDays := f.ExpiringBadgeIn
	if badgeDays <= 0 {
		badgeDays = 30
	}

	var out []domain.Voucher
	var counts VoucherStatusCounts
	for rows.Next() {
		v, err := scanVoucher(rows)
		if err != nil {
			return nil, VoucherStatusCounts{}, err
		}
		domain.DeriveStatus(v, today, badgeDays)

		if v.Status != domain.StatusDeleted {
			counts.All++
			switch v.Status {
			case domain.StatusAvailable, domain.StatusPartiallyUsed, domain.StatusUpcoming:
				counts.Active++
			case domain.StatusClosed:
				counts.Closed++
			}
		}

		// Apply derived status filter
		if f.Status != "" && f.Status != "all" {
			switch f.Status {
			case "active":
				if v.Status != domain.StatusAvailable && v.Status != domain.StatusPartiallyUsed && v.Status != domain.StatusUpcoming {
					continue
				}
			default:
				if string(v.Status) != f.Status {
					continue
				}
			}
		}

		if f.ExpiringWithin != nil {
			if (v.Status != domain.StatusAvailable && v.Status != domain.StatusPartiallyUsed) ||
				v.DaysUntilExpiry == nil || *v.DaysUntilExpiry < 0 || *v.DaysUntilExpiry > *f.ExpiringWithin {
				continue
			}
		}

		out = append(out, *v)
	}
	return out, counts, rows.Err()
}

// --- Usage, Cancel, Adjust, Close, Reopen ---

type RecordUsageInput struct {
	EntryType domain.UsageEntryType `json:"entry_type"` // "use" or "adjust"
	Amount    int64                 `json:"amount"`     // for "use": positive usage amount (converted to negative delta); for "adjust": signed delta
	UsedAt    string                `json:"used_at"`    // optional; defaults to now RFC3339
	Note      string                `json:"note"`
}

func (r *Repository) RecordUsage(ctx context.Context, voucherID int64, in RecordUsageInput) (*domain.UsageLog, *domain.Voucher, error) {
	if in.EntryType == "" {
		in.EntryType = domain.EntryUse
	}
	if in.EntryType != domain.EntryUse && in.EntryType != domain.EntryAdjust {
		return nil, nil, fmt.Errorf("%w: entry_type は use または adjust を指定してください", domain.ErrValidation)
	}

	var delta int64
	note := strings.TrimSpace(in.Note)
	switch in.EntryType {
	case domain.EntryUse:
		if in.Amount <= 0 {
			return nil, nil, fmt.Errorf("%w: 利用量は 1 以上の整数で指定してください", domain.ErrValidation)
		}
		delta = -in.Amount
	case domain.EntryAdjust:
		if in.Amount == 0 {
			return nil, nil, fmt.Errorf("%w: 補正量には 0 以外の整数を指定してください", domain.ErrValidation)
		}
		if note == "" {
			return nil, nil, fmt.Errorf("%w: 補正 (adjust) にはメモが必須です", domain.ErrValidation)
		}
		delta = in.Amount
	}

	now := r.clk.NowRFC3339()
	usedAt := strings.TrimSpace(in.UsedAt)
	if usedAt == "" {
		usedAt = now
	} else if len(usedAt) == 10 {
		if _, err := clock.ParseDate(usedAt); err != nil {
			return nil, nil, fmt.Errorf("%w: 利用日が不正です (%s)", domain.ErrValidation, usedAt)
		}
	} else if _, err := time.Parse(time.RFC3339, usedAt); err != nil {
		return nil, nil, fmt.Errorf("%w: 利用日の形式が不正です (%s)", domain.ErrValidation, usedAt)
	}
	var notePtr *string
	if note != "" {
		notePtr = &note
	}

	var createdLog domain.UsageLog
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		var remaining int64
		var deletedAt, closedAt sql.NullString
		err := tx.QueryRowContext(ctx, `
			SELECT remaining_amount, deleted_at, closed_at FROM vouchers WHERE id = ?
		`, voucherID).Scan(&remaining, &deletedAt, &closedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if deletedAt.Valid && deletedAt.String != "" {
			return domain.ErrVoucherDeleted
		}
		if closedAt.Valid && closedAt.String != "" {
			return domain.ErrVoucherClosed
		}

		nextRem, err := domain.SafeAddInt64(remaining, delta)
		if err != nil {
			return err
		}
		if nextRem < 0 {
			return fmt.Errorf("%w: 残高 %d に対して %d は処理できません", domain.ErrInsufficientFunds, remaining, -delta)
		}

		res, err := tx.ExecContext(ctx, `
			INSERT INTO usage_logs (voucher_id, entry_type, delta, cancel_of, used_at, note, created_at)
			VALUES (?, ?, ?, NULL, ?, ?, ?)
		`, voucherID, string(in.EntryType), delta, usedAt, notePtr, now)
		if err != nil {
			return fmt.Errorf("利用履歴の登録に失敗しました: %w", err)
		}
		logID, err := res.LastInsertId()
		if err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE vouchers SET remaining_amount = ?, updated_at = ? WHERE id = ?
		`, nextRem, now, voucherID); err != nil {
			return fmt.Errorf("残高の更新に失敗しました: %w", err)
		}

		createdLog = domain.UsageLog{
			ID:        logID,
			VoucherID: voucherID,
			EntryType: in.EntryType,
			Delta:     delta,
			UsedAt:    usedAt,
			Note:      notePtr,
			CreatedAt: now,
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	v, err := r.GetVoucher(ctx, voucherID)
	if err != nil {
		return nil, nil, err
	}
	return &createdLog, v, nil
}

// CancelUsage creates a single compensating 'cancel' row for an existing 'use' log.
func (r *Repository) CancelUsage(ctx context.Context, usageID int64, note string) (*domain.UsageLog, *domain.Voucher, error) {
	now := r.clk.NowRFC3339()
	note = strings.TrimSpace(note)
	var notePtr *string
	if note != "" {
		notePtr = &note
	}

	var cancelLog domain.UsageLog
	var voucherID int64
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		var entryType string
		var origDelta int64
		err := tx.QueryRowContext(ctx, `
			SELECT voucher_id, entry_type, delta FROM usage_logs WHERE id = ?
		`, usageID).Scan(&voucherID, &entryType, &origDelta)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if entryType != string(domain.EntryUse) || origDelta >= 0 {
			return domain.ErrInvalidCancel
		}

		// Ensure not already canceled
		var existingCancelID int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM usage_logs WHERE cancel_of = ?`, usageID).Scan(&existingCancelID)
		if err == nil {
			return domain.ErrAlreadyCanceled
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		var remaining int64
		var deletedAt sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT remaining_amount, deleted_at FROM vouchers WHERE id = ?`, voucherID).Scan(&remaining, &deletedAt)
		if err != nil {
			return err
		}
		if deletedAt.Valid && deletedAt.String != "" {
			return domain.ErrVoucherDeleted
		}

		refundDelta := -origDelta // positive
		nextRem, err := domain.SafeAddInt64(remaining, refundDelta)
		if err != nil {
			return err
		}

		res, err := tx.ExecContext(ctx, `
			INSERT INTO usage_logs (voucher_id, entry_type, delta, cancel_of, used_at, note, created_at)
			VALUES (?, 'cancel', ?, ?, ?, ?, ?)
		`, voucherID, refundDelta, usageID, now, notePtr, now)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return domain.ErrAlreadyCanceled
			}
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE vouchers SET remaining_amount = ?, updated_at = ? WHERE id = ?
		`, nextRem, now, voucherID); err != nil {
			return err
		}

		cancelOf := usageID
		cancelLog = domain.UsageLog{
			ID:        id,
			VoucherID: voucherID,
			EntryType: domain.EntryCancel,
			Delta:     refundDelta,
			CancelOf:  &cancelOf,
			UsedAt:    now,
			Note:      notePtr,
			CreatedAt: now,
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	v, err := r.GetVoucher(ctx, voucherID)
	if err != nil {
		return nil, nil, err
	}
	return &cancelLog, v, nil
}

func (r *Repository) CloseVoucher(ctx context.Context, voucherID int64, reason domain.CloseReason) (*domain.Voucher, error) {
	if reason == "" {
		reason = domain.CloseManuallyUsed
	}
	if !reason.Valid() {
		return nil, fmt.Errorf("%w: 終了理由 (close_reason) は manually_used または abandoned を指定してください", domain.ErrValidation)
	}
	now := r.clk.NowRFC3339()
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE vouchers SET closed_at = ?, close_reason = ?, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL
		`, now, string(reason), now, voucherID)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r.GetVoucher(ctx, voucherID)
}

func (r *Repository) ReopenVoucher(ctx context.Context, voucherID int64) (*domain.Voucher, error) {
	now := r.clk.NowRFC3339()
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE vouchers SET closed_at = NULL, close_reason = NULL, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL
		`, now, voucherID)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r.GetVoucher(ctx, voucherID)
}

func (r *Repository) ListUsageLogs(ctx context.Context, voucherID *int64, limit int) ([]domain.UsageLog, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var rows *sql.Rows
	var err error
	if voucherID != nil {
		rows, err = r.db.SQL().QueryContext(ctx, `
			SELECT u.id, u.voucher_id, v.issuer, v.title, v.unit,
			       u.entry_type, u.delta, u.cancel_of,
			       EXISTS(SELECT 1 FROM usage_logs c WHERE c.cancel_of = u.id),
			       u.used_at, u.note, u.created_at
			FROM usage_logs u
			JOIN vouchers v ON v.id = u.voucher_id
			WHERE u.voucher_id = ?
			ORDER BY u.used_at DESC, u.id DESC
			LIMIT ?
		`, *voucherID, limit)
	} else {
		rows, err = r.db.SQL().QueryContext(ctx, `
			SELECT u.id, u.voucher_id, v.issuer, v.title, v.unit,
			       u.entry_type, u.delta, u.cancel_of,
			       EXISTS(SELECT 1 FROM usage_logs c WHERE c.cancel_of = u.id),
			       u.used_at, u.note, u.created_at
			FROM usage_logs u
			JOIN vouchers v ON v.id = u.voucher_id
			WHERE v.deleted_at IS NULL
			ORDER BY u.used_at DESC, u.id DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("利用履歴の取得に失敗しました: %w", err)
	}
	defer rows.Close()

	var out []domain.UsageLog
	for rows.Next() {
		var l domain.UsageLog
		var entryType string
		var cancelOf sql.NullInt64
		var note sql.NullString
		var canceledInt int
		if err := rows.Scan(
			&l.ID, &l.VoucherID, &l.VoucherIssuer, &l.VoucherTitle, &l.VoucherUnit,
			&entryType, &l.Delta, &cancelOf, &canceledInt,
			&l.UsedAt, &note, &l.CreatedAt,
		); err != nil {
			return nil, err
		}
		l.EntryType = domain.UsageEntryType(entryType)
		if cancelOf.Valid {
			v := cancelOf.Int64
			l.CancelOf = &v
		}
		l.Canceled = canceledInt != 0
		if note.Valid {
			s := note.String
			l.Note = &s
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// --- Images ---

func (r *Repository) InsertImage(ctx context.Context, img domain.VoucherImage) (*domain.VoucherImage, error) {
	if !img.Role.Valid() {
		img.Role = domain.RoleFront
	}
	now := r.clk.NowRFC3339()
	if img.CreatedAt == "" {
		img.CreatedAt = now
	}
	err := r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO voucher_images (voucher_id, path, role, sha256, ocr_json, ocr_model, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`, img.VoucherID, img.Path, string(img.Role), img.SHA256, img.OCRJSON, img.OCRModel, img.CreatedAt)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		img.ID = id
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &img, nil
}

func (r *Repository) GetImage(ctx context.Context, id int64) (*domain.VoucherImage, error) {
	row := r.db.SQL().QueryRowContext(ctx, `
		SELECT id, voucher_id, path, role, sha256, ocr_json, ocr_model, created_at
		FROM voucher_images WHERE id = ?
	`, id)
	img, err := scanImage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return img, err
}

func (r *Repository) FindImagesBySHA256(ctx context.Context, sha string) ([]domain.VoucherImage, error) {
	rows, err := r.db.SQL().QueryContext(ctx, `
		SELECT id, voucher_id, path, role, sha256, ocr_json, ocr_model, created_at
		FROM voucher_images WHERE sha256 = ? AND voucher_id IS NOT NULL
	`, sha)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.VoucherImage
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *img)
	}
	return out, rows.Err()
}

func (r *Repository) ListVoucherImages(ctx context.Context, voucherID int64) ([]domain.VoucherImage, error) {
	rows, err := r.db.SQL().QueryContext(ctx, `
		SELECT id, voucher_id, path, role, sha256, ocr_json, ocr_model, created_at
		FROM voucher_images WHERE voucher_id = ? ORDER BY id ASC
	`, voucherID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.VoucherImage
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *img)
	}
	return out, rows.Err()
}

func (r *Repository) AttachImageToVoucher(ctx context.Context, imageID, voucherID int64, newRelPath string, role domain.ImageRole) error {
	if !role.Valid() {
		role = domain.RoleFront
	}
	return r.db.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE voucher_images SET voucher_id = ?, path = ?, role = ? WHERE id = ?
		`, voucherID, newRelPath, string(role), imageID)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

func (r *Repository) UpdateImageOCR(ctx context.Context, imageID int64, ocrJSON, ocrModel string) error {
	return r.db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE voucher_images SET ocr_json = ?, ocr_model = ? WHERE id = ?
		`, ocrJSON, ocrModel, imageID)
		return err
	})
}

func (r *Repository) ListAllCommittedImages(ctx context.Context) ([]domain.VoucherImage, error) {
	rows, err := r.db.SQL().QueryContext(ctx, `
		SELECT id, voucher_id, path, role, sha256, ocr_json, ocr_model, created_at
		FROM voucher_images WHERE voucher_id IS NOT NULL ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.VoucherImage
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *img)
	}
	return out, rows.Err()
}

func (r *Repository) DeleteExpiredDraftImages(ctx context.Context, olderThanRFC3339 string) ([]string, error) {
	rows, err := r.db.SQL().QueryContext(ctx, `
		SELECT id, path FROM voucher_images WHERE voucher_id IS NULL AND created_at < ?
	`, olderThanRFC3339)
	if err != nil {
		return nil, err
	}
	var ids []int64
	var paths []string
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
		paths = append(paths, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	err = r.db.WithTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM voucher_images WHERE id = ? AND voucher_id IS NULL`, id); err != nil {
				return err
			}
		}
		return nil
	})
	return paths, err
}

// --- Integrity Verification (spec section 5.2 & 11.1 `check`) ---

// VerifyIntegrity checks initial_amount + SUM(usage_logs.delta) == remaining_amount for ALL vouchers.
func (r *Repository) VerifyIntegrity(ctx context.Context) (totalChecked int, issues []domain.IntegrityIssue, err error) {
	rows, err := r.db.SQL().QueryContext(ctx, `
		SELECT v.id, v.issuer, v.title, v.initial_amount, v.remaining_amount,
		       COALESCE(SUM(u.delta), 0)
		FROM vouchers v
		LEFT JOIN usage_logs u ON u.voucher_id = v.id
		GROUP BY v.id
		ORDER BY v.id ASC
	`)
	if err != nil {
		return 0, nil, fmt.Errorf("残高検算クエリに失敗しました: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id, initial, remaining, sumDelta int64
		var issuer, title string
		if err := rows.Scan(&id, &issuer, &title, &initial, &remaining, &sumDelta); err != nil {
			return totalChecked, issues, err
		}
		totalChecked++
		expected := initial + sumDelta
		if expected != remaining {
			issues = append(issues, domain.IntegrityIssue{
				VoucherID:         id,
				Issuer:            issuer,
				Title:             title,
				InitialAmount:     initial,
				SumDelta:          sumDelta,
				ExpectedRemaining: expected,
				ActualRemaining:   remaining,
			})
		}
	}
	return totalChecked, issues, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanVoucher(s scanner) (*domain.Voucher, error) {
	var v domain.Voucher
	var catID sql.NullInt64
	var kind string
	var validFrom, expiresAt, code, codeFormat, conditions, memo, closedAt, closeReason, deletedAt sql.NullString

	err := s.Scan(
		&v.ID, &v.Issuer, &v.Title, &catID, &v.CategoryName,
		&kind, &v.InitialAmount, &v.RemainingAmount, &v.Unit,
		&validFrom, &expiresAt, &code, &codeFormat,
		&conditions, &memo, &closedAt, &closeReason,
		&deletedAt, &v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	v.Kind = domain.VoucherKind(kind)
	if catID.Valid {
		id := catID.Int64
		v.CategoryID = &id
	}
	if validFrom.Valid {
		val := validFrom.String
		v.ValidFrom = &val
	}
	if expiresAt.Valid {
		val := expiresAt.String
		v.ExpiresAt = &val
	}
	if code.Valid {
		val := code.String
		v.Code = &val
	}
	if codeFormat.Valid {
		val := codeFormat.String
		v.CodeFormat = &val
	}
	if conditions.Valid {
		val := conditions.String
		v.Conditions = &val
	}
	if memo.Valid {
		val := memo.String
		v.Memo = &val
	}
	if closedAt.Valid {
		val := closedAt.String
		v.ClosedAt = &val
	}
	if closeReason.Valid {
		val := closeReason.String
		v.CloseReason = &val
	}
	if deletedAt.Valid {
		val := deletedAt.String
		v.DeletedAt = &val
	}
	return &v, nil
}

func scanImage(s scanner) (*domain.VoucherImage, error) {
	var img domain.VoucherImage
	var vid sql.NullInt64
	var role string
	var ocrJSON, ocrModel sql.NullString
	if err := s.Scan(&img.ID, &vid, &img.Path, &role, &img.SHA256, &ocrJSON, &ocrModel, &img.CreatedAt); err != nil {
		return nil, err
	}
	if vid.Valid {
		v := vid.Int64
		img.VoucherID = &v
	}
	img.Role = domain.ImageRole(role)
	if ocrJSON.Valid {
		val := ocrJSON.String
		img.OCRJSON = &val
	}
	if ocrModel.Valid {
		val := ocrModel.String
		img.OCRModel = &val
	}
	return &img, nil
}
