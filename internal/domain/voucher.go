package domain

import (
	"errors"
	"fmt"
	"math"

	"otokuman/internal/clock"
)

type VoucherKind string

const (
	KindTicket VoucherKind = "ticket"
	KindPoints VoucherKind = "points"
	KindAmount VoucherKind = "amount"
)

func (k VoucherKind) Valid() bool {
	return k == KindTicket || k == KindPoints || k == KindAmount
}

type CloseReason string

const (
	CloseManuallyUsed CloseReason = "manually_used"
	CloseAbandoned    CloseReason = "abandoned"
)

func (r CloseReason) Valid() bool {
	return r == CloseManuallyUsed || r == CloseAbandoned
}

type UsageEntryType string

const (
	EntryUse    UsageEntryType = "use"
	EntryCancel UsageEntryType = "cancel"
	EntryAdjust UsageEntryType = "adjust"
)

type ImageRole string

const (
	RoleFront ImageRole = "front"
	RoleBack  ImageRole = "back"
	RoleOther ImageRole = "other"
)

func (r ImageRole) Valid() bool {
	return r == RoleFront || r == RoleBack || r == RoleOther
}

type Status string

const (
	StatusDeleted       Status = "deleted"
	StatusClosed        Status = "closed"
	StatusUpcoming      Status = "upcoming"
	StatusExpired       Status = "expired"
	StatusPartiallyUsed Status = "partially_used"
	StatusAvailable     Status = "available"
)

func (s Status) LabelJP(closeReason *string) string {
	switch s {
	case StatusDeleted:
		return "削除済み"
	case StatusClosed:
		if closeReason != nil && *closeReason == string(CloseAbandoned) {
			return "放棄"
		}
		return "利用完了"
	case StatusUpcoming:
		return "利用開始前"
	case StatusExpired:
		return "期限切れ"
	case StatusPartiallyUsed:
		return "一部利用中"
	case StatusAvailable:
		return "利用可能"
	default:
		return "不明"
	}
}

type Category struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	SortOrder int    `json:"sort_order"`
}

type Voucher struct {
	ID              int64       `json:"id"`
	Issuer          string      `json:"issuer"`
	Title           string      `json:"title"`
	CategoryID      *int64      `json:"category_id"`
	CategoryName    string      `json:"category_name,omitempty"`
	Kind            VoucherKind `json:"kind"`
	InitialAmount   int64       `json:"initial_amount"`
	RemainingAmount int64       `json:"remaining_amount"`
	Unit            string      `json:"unit"`
	ValidFrom       *string     `json:"valid_from"`
	ExpiresAt       *string     `json:"expires_at"`
	Code            *string     `json:"code"`
	CodeFormat      *string     `json:"code_format"`
	Conditions      *string     `json:"conditions"`
	Memo            *string     `json:"memo"`
	ClosedAt        *string     `json:"closed_at"`
	CloseReason     *string     `json:"close_reason"`
	DeletedAt       *string     `json:"deleted_at"`
	CreatedAt       string      `json:"created_at"`
	UpdatedAt       string      `json:"updated_at"`

	// Derived fields (not stored in DB)
	Status          Status `json:"status"`
	StatusLabel     string `json:"status_label"`
	DaysUntilExpiry *int   `json:"days_until_expiry,omitempty"`
	ExpiringSoon    bool   `json:"expiring_soon"`
}

type VoucherImage struct {
	ID        int64     `json:"id"`
	VoucherID *int64    `json:"voucher_id"`
	Path      string    `json:"path"`
	Role      ImageRole `json:"role"`
	SHA256    string    `json:"sha256"`
	OCRJSON   *string   `json:"ocr_json,omitempty"`
	OCRModel  *string   `json:"ocr_model,omitempty"`
	CreatedAt string    `json:"created_at"`
}

type UsageLog struct {
	ID            int64          `json:"id"`
	VoucherID     int64          `json:"voucher_id"`
	VoucherIssuer string         `json:"voucher_issuer,omitempty"`
	VoucherTitle  string         `json:"voucher_title,omitempty"`
	VoucherUnit   string         `json:"voucher_unit,omitempty"`
	EntryType     UsageEntryType `json:"entry_type"`
	Delta         int64          `json:"delta"`
	CancelOf      *int64         `json:"cancel_of"`
	Canceled      bool           `json:"canceled,omitempty"`
	UsedAt        string         `json:"used_at"`
	Note          *string        `json:"note"`
	CreatedAt     string         `json:"created_at"`
}

type IntegrityIssue struct {
	VoucherID         int64
	Issuer            string
	Title             string
	InitialAmount     int64
	SumDelta          int64
	ExpectedRemaining int64
	ActualRemaining   int64
}

var (
	ErrNotFound          = errors.New("対象のデータが見つかりません")
	ErrInsufficientFunds = errors.New("残高が不足しています")
	ErrAlreadyCanceled   = errors.New("この利用履歴はすでに取り消されています")
	ErrInvalidCancel     = errors.New("取り消し対象は利用履歴のみです")
	ErrOverflow          = errors.New("数値が許容範囲を超えています")
	ErrValidation        = errors.New("入力値が不正です")
	ErrVoucherClosed     = errors.New("この券はすでに利用完了しています")
	ErrVoucherDeleted    = errors.New("この券は削除されています")
)

// DeriveStatus computes the derived status according to spec section 5.3.
// Priority: deleted > closed (remaining=0 or closed_at!=nil) > upcoming > expired > partially_used > available.
func DeriveStatus(v *Voucher, today string, expiringWithinDays int) {
	if expiringWithinDays <= 0 {
		expiringWithinDays = 30
	}

	v.DaysUntilExpiry = nil
	v.ExpiringSoon = false

	if v.ExpiresAt != nil && *v.ExpiresAt != "" {
		if days, err := clock.DaysUntil(today, *v.ExpiresAt); err == nil {
			v.DaysUntilExpiry = &days
		}
	}

	switch {
	case v.DeletedAt != nil && *v.DeletedAt != "":
		v.Status = StatusDeleted
	case v.RemainingAmount == 0 || (v.ClosedAt != nil && *v.ClosedAt != ""):
		v.Status = StatusClosed
	case v.ValidFrom != nil && *v.ValidFrom != "" && *v.ValidFrom > today:
		v.Status = StatusUpcoming
	case v.ExpiresAt != nil && *v.ExpiresAt != "" && *v.ExpiresAt < today:
		v.Status = StatusExpired
	case v.RemainingAmount < v.InitialAmount:
		v.Status = StatusPartiallyUsed
	default:
		v.Status = StatusAvailable
	}

	v.StatusLabel = v.Status.LabelJP(v.CloseReason)

	if (v.Status == StatusAvailable || v.Status == StatusPartiallyUsed) && v.DaysUntilExpiry != nil {
		if *v.DaysUntilExpiry >= 0 && *v.DaysUntilExpiry <= expiringWithinDays {
			v.ExpiringSoon = true
		}
	}
}

// SafeAddInt64 adds two int64 values and checks for overflow/underflow.
func SafeAddInt64(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, fmt.Errorf("%w: %d + %d", ErrOverflow, a, b)
	}
	return a + b, nil
}
