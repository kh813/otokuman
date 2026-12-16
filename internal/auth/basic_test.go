package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"otokuman/internal/clock"
	"otokuman/internal/config"
	"otokuman/internal/db"
)

func TestPasswordHashAndVerify(t *testing.T) {
	if _, err := HashPassword("12345"); err == nil {
		t.Fatal("expected error for password shorter than 6 chars")
	}
	h, err := HashPassword("my-secret-pass-2026")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !VerifyPassword("my-secret-pass-2026", h) {
		t.Fatal("VerifyPassword failed for matching password")
	}
	if VerifyPassword("wrong-password", h) {
		t.Fatal("VerifyPassword matched wrong password")
	}
}

func TestBasicLockManagerLifecycleAndRateLimit(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	database, err := db.Open(filepath.Join(tmp, "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	fc := clock.NewFixed(time.Date(2026, 12, 17, 7, 30, 0, 0, clock.JST()))
	if _, _, err := database.Migrate(ctx, "", fc); err != nil {
		t.Fatal(err)
	}

	mgr := NewBasicLockManager(config.AuthConfig{Mode: "none"}, database, fc)
	if mgr.IsEnabled() {
		t.Fatal("expected basic lock disabled initially")
	}

	// Enable password lock via DB
	st, err := mgr.SetPassword(ctx, "admin", "secure-pass-99")
	if err != nil {
		t.Fatalf("SetPassword failed: %v", err)
	}
	if !st.Enabled || st.Username != "admin" || st.Source != "db" {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Missing Authorization header rejected
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/", nil)
	reqNoAuth.RemoteAddr = "192.168.1.10:50000"
	if ok, limited := mgr.CheckRequest(reqNoAuth); ok || limited {
		t.Fatalf("missing auth = (%v, %v), want (false, false)", ok, limited)
	}

	// Valid Basic credentials accepted
	reqOK := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOK.RemoteAddr = "192.168.1.10:50001"
	reqOK.SetBasicAuth("admin", "secure-pass-99")
	if ok, limited := mgr.CheckRequest(reqOK); !ok || limited {
		t.Fatalf("valid auth = (%v, %v), want (true, false)", ok, limited)
	}

	// 5 consecutive wrong passwords trigger temporary IP lockout
	for i := 0; i < 5; i++ {
		bad := httptest.NewRequest(http.MethodGet, "/", nil)
		bad.RemoteAddr = "192.168.1.20:51000"
		bad.SetBasicAuth("admin", "bad-pass")
		ok, _ := mgr.CheckRequest(bad)
		if ok {
			t.Fatal("wrong password must not succeed")
		}
	}
	reqDuringLock := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDuringLock.RemoteAddr = "192.168.1.20:51001"
	reqDuringLock.SetBasicAuth("admin", "secure-pass-99")
	if ok, limited := mgr.CheckRequest(reqDuringLock); ok || !limited {
		t.Fatalf("during lockout = (%v, %v), want (false, true)", ok, limited)
	}

	// Reload from DB in a fresh manager preserves state
	mgr2 := NewBasicLockManager(config.AuthConfig{Mode: "none"}, database, fc)
	if !mgr2.IsEnabled() || mgr2.Status().Username != "admin" {
		t.Fatalf("reloaded manager lost basic lock state: %+v", mgr2.Status())
	}

	// Disable requires matching current password when not forceAdmin
	if _, err := mgr2.Disable(ctx, "wrong-pass", false); err == nil {
		t.Fatal("expected error when disabling with wrong current password")
	}
	stAfter, err := mgr2.Disable(ctx, "secure-pass-99", false)
	if err != nil || stAfter.Enabled {
		t.Fatalf("Disable failed: (%+v, %v)", stAfter, err)
	}
}
