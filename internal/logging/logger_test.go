package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"otokuman/internal/clock"
)

func TestLoggerRotationRetentionAndRedaction(t *testing.T) {
	dir := t.TempDir()
	baseTime := time.Date(2026, 12, 13, 10, 0, 0, 0, clock.JST())
	fc := clock.NewFixed(baseTime)

	// Create an old log (35 days ago) and a recent log (5 days ago)
	oldFile := filepath.Join(dir, "otokuman-2026-11-08.jsonl")
	recentFile := filepath.Join(dir, "otokuman-2026-12-08.jsonl")
	if err := os.WriteFile(oldFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recentFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	l, err := New(dir, fc, &buf)
	if err != nil {
		t.Fatalf("New logger failed: %v", err)
	}
	defer l.Close()

	// Old file should have been pruned, recent file kept
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected old log %s to be pruned", oldFile)
	}
	if _, err := os.Stat(recentFile); err != nil {
		t.Fatalf("expected recent log %s to be retained", recentFile)
	}

	// Log sensitive data and verify redaction
	fakeJWT := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyMSJ9.signaturepart12345"
	fakeWebhook := "https://hooks.slack.com/services/T000/B000/SECRETKEY"
	l.Info("api", "failed calling "+fakeWebhook+" with "+fakeJWT, map[string]any{
		"code":     "9999-8888-7777",
		"pin":      "1234",
		"raw_text": "秘匿OCR全文",
		"safe":     "ok",
	})

	raw := buf.String()
	for _, forbidden := range []string{"9999-8888-7777", "1234", "秘匿OCR全文", "SECRETKEY", "signaturepart12345"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("sensitive string %q leaked into log: %s", forbidden, raw)
		}
	}

	var parsed map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &parsed); err != nil {
		t.Fatalf("log output is not valid JSON: %v", err)
	}
	fields := parsed["fields"].(map[string]any)
	if fields["code"] != RedactedMarker || fields["safe"] != "ok" {
		t.Fatalf("unexpected fields: %+v", fields)
	}

	// Advance date to next day and verify daily rotation
	fc.Advance(24 * time.Hour)
	l.Info("scheduler", "next day tick", nil)

	day1 := filepath.Join(dir, "otokuman-2026-12-13.jsonl")
	day2 := filepath.Join(dir, "otokuman-2026-12-14.jsonl")
	if _, err := os.Stat(day1); err != nil {
		t.Fatalf("expected day1 log: %v", err)
	}
	if _, err := os.Stat(day2); err != nil {
		t.Fatalf("expected day2 rotated log: %v", err)
	}
}
