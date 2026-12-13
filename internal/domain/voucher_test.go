package domain

import "testing"

func strPtr(s string) *string { return &s }

func TestDeriveStatusPriorityAndExpiringBadge(t *testing.T) {
	today := "2026-12-13"

	cases := []struct {
		name         string
		v            Voucher
		wantStatus   Status
		wantLabel    string
		wantExpiring bool
	}{
		{
			name:       "deleted has highest priority",
			v:          Voucher{InitialAmount: 1000, RemainingAmount: 0, DeletedAt: strPtr("2026-12-13T00:00:00+09:00")},
			wantStatus: StatusDeleted,
			wantLabel:  "削除済み",
		},
		{
			name:       "closed via remaining=0",
			v:          Voucher{InitialAmount: 1000, RemainingAmount: 0, ExpiresAt: strPtr("2026-12-01")},
			wantStatus: StatusClosed,
			wantLabel:  "使用済み",
		},
		{
			name: "closed via abandoned reason",
			v: Voucher{
				InitialAmount:   1000,
				RemainingAmount: 500,
				ClosedAt:        strPtr("2026-12-13T00:00:00+09:00"),
				CloseReason:     strPtr(string(CloseAbandoned)),
			},
			wantStatus: StatusClosed,
			wantLabel:  "放棄",
		},
		{
			name:       "upcoming before valid_from",
			v:          Voucher{InitialAmount: 1000, RemainingAmount: 1000, ValidFrom: strPtr("2026-12-14"), ExpiresAt: strPtr("2026-12-20")},
			wantStatus: StatusUpcoming,
			wantLabel:  "利用開始前",
		},
		{
			name:       "expired before today",
			v:          Voucher{InitialAmount: 1000, RemainingAmount: 1000, ExpiresAt: strPtr("2026-12-12")},
			wantStatus: StatusExpired,
			wantLabel:  "期限切れ",
		},
		{
			name:         "valid through end of today (expires_at == today)",
			v:            Voucher{InitialAmount: 1000, RemainingAmount: 1000, ExpiresAt: strPtr("2026-12-13")},
			wantStatus:   StatusAvailable,
			wantLabel:    "利用可能",
			wantExpiring: true,
		},
		{
			name:         "partially used and expiring soon (within 30d)",
			v:            Voucher{InitialAmount: 10000, RemainingAmount: 7000, ExpiresAt: strPtr("2027-01-12")},
			wantStatus:   StatusPartiallyUsed,
			wantLabel:    "一部利用中",
			wantExpiring: true,
		},
		{
			name:         "available beyond 30d is not expiring soon",
			v:            Voucher{InitialAmount: 10000, RemainingAmount: 10000, ExpiresAt: strPtr("2027-01-13")},
			wantStatus:   StatusAvailable,
			wantLabel:    "利用可能",
			wantExpiring: false,
		},
		{
			name:         "no expiry is available and not expiring soon",
			v:            Voucher{InitialAmount: 5, RemainingAmount: 5},
			wantStatus:   StatusAvailable,
			wantLabel:    "利用可能",
			wantExpiring: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.v
			DeriveStatus(&v, today, 30)
			if v.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", v.Status, tc.wantStatus)
			}
			if v.StatusLabel != tc.wantLabel {
				t.Fatalf("StatusLabel = %q, want %q", v.StatusLabel, tc.wantLabel)
			}
			if v.ExpiringSoon != tc.wantExpiring {
				t.Fatalf("ExpiringSoon = %v, want %v", v.ExpiringSoon, tc.wantExpiring)
			}
		})
	}
}
