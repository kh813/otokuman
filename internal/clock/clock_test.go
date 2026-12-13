package clock

import (
	"strings"
	"testing"
	"time"
)

func TestJSTFixedClockAndHelpers(t *testing.T) {
	// UTC 2026-12-13 16:30:00 -> JST 2026-12-14 01:30:00+09:00
	utc := time.Date(2026, 12, 13, 16, 30, 0, 0, time.UTC)
	fc := NewFixed(utc)

	if got := fc.Today(); got != "2026-12-14" {
		t.Fatalf("Today() = %q, want 2026-12-14", got)
	}
	rfc := fc.NowRFC3339()
	if !strings.HasSuffix(rfc, "+09:00") {
		t.Fatalf("NowRFC3339() = %q, want +09:00 suffix", rfc)
	}

	fc.Advance(24 * time.Hour)
	if got := fc.Today(); got != "2026-12-15" {
		t.Fatalf("after Advance Today() = %q, want 2026-12-15", got)
	}

	days, err := DaysUntil("2026-12-15", "2026-12-22")
	if err != nil {
		t.Fatalf("DaysUntil unexpected error: %v", err)
	}
	if days != 7 {
		t.Fatalf("DaysUntil = %d, want 7", days)
	}

	past, err := DaysUntil("2026-12-15", "2026-12-14")
	if err != nil || past != -1 {
		t.Fatalf("DaysUntil past = (%d, %v), want (-1, nil)", past, err)
	}

	if _, err := ParseDate("2026-02-30"); err == nil {
		t.Fatal("expected error for invalid calendar date 2026-02-30")
	}
}
