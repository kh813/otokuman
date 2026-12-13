package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"otokuman/internal/clock"
)

const (
	LogPrefix      = "otokuman-"
	LogSuffix      = ".jsonl"
	RetentionDays  = 30
	RedactedMarker = "[REDACTED]"
)

var (
	sensitiveKeys = map[string]struct{}{
		"code":                    {},
		"pin":                     {},
		"raw_text":                {},
		"jwt":                     {},
		"token":                   {},
		"update_token":            {},
		"webhook_url":             {},
		"url":                     {},
		"authorization":           {},
		"cf_access_jwt_assertion": {},
		"secret":                  {},
		"password":                {},
	}

	reWebhookURL = regexp.MustCompile(`https?://(?:hooks\.slack\.com|chat\.googleapis\.com)/[^\s"'<>]+`)
	reJWT        = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	reBearer     = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/=-]{8,}`)
)

// SanitizeString removes secrets such as webhook URLs, JWTs, and Bearer tokens from free text.
func SanitizeString(s string) string {
	s = reWebhookURL.ReplaceAllString(s, RedactedMarker)
	s = reJWT.ReplaceAllString(s, RedactedMarker)
	s = reBearer.ReplaceAllString(s, "Bearer "+RedactedMarker)
	return s
}

// Logger writes structured JSON Lines logs with daily JST rotation, 30-day retention, and secret redaction.
type Logger struct {
	mu      sync.Mutex
	dir     string
	clk     clock.Clock
	curDate string
	file    *os.File
	mirror  io.Writer
}

type entry struct {
	Timestamp string         `json:"ts"`
	Level     string         `json:"level"`
	Component string         `json:"component,omitempty"`
	Message   string         `json:"msg"`
	Fields    map[string]any `json:"fields,omitempty"`
}

// New creates a Logger that writes daily JSONL files under dir.
// If dir is empty, logs are only written to mirror (if provided).
func New(dir string, clk clock.Clock, mirror io.Writer) (*Logger, error) {
	if clk == nil {
		clk = clock.NewReal()
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("ログディレクトリの作成に失敗しました: %w", err)
		}
	}
	l := &Logger{
		dir:    dir,
		clk:    clk,
		mirror: mirror,
	}
	if dir != "" {
		if err := l.rotateLocked(clk.Today()); err != nil {
			return nil, err
		}
		_ = l.PruneOld()
	}
	return l, nil
}

func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		err := l.file.Close()
		l.file = nil
		return err
	}
	return nil
}

func (l *Logger) Info(component, msg string, fields map[string]any) {
	l.log("INFO", component, msg, fields)
}

func (l *Logger) Warn(component, msg string, fields map[string]any) {
	l.log("WARN", component, msg, fields)
}

func (l *Logger) Error(component, msg string, fields map[string]any) {
	l.log("ERROR", component, msg, fields)
}

func (l *Logger) Audit(component, msg string, fields map[string]any) {
	l.log("AUDIT", component, msg, fields)
}

func (l *Logger) log(level, component, msg string, fields map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clk.Now()
	today := now.Format("2006-01-02")

	if l.dir != "" && (l.file == nil || l.curDate != today) {
		if err := l.rotateLocked(today); err == nil {
			_ = l.pruneOldLocked(now)
		}
	}

	var sanitized map[string]any
	if len(fields) > 0 {
		sanitized = make(map[string]any, len(fields))
		for k, v := range fields {
			lk := strings.ToLower(strings.TrimSpace(k))
			if _, sensitive := sensitiveKeys[lk]; sensitive {
				sanitized[k] = RedactedMarker
				continue
			}
			sanitized[k] = sanitizeValue(v)
		}
	}

	e := entry{
		Timestamp: now.Format(time.RFC3339),
		Level:     level,
		Component: component,
		Message:   SanitizeString(msg),
		Fields:    sanitized,
	}

	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	line = append(line, '\n')

	if l.file != nil {
		_, _ = l.file.Write(line)
	}
	if l.mirror != nil {
		_, _ = l.mirror.Write(line)
	}
}

func sanitizeValue(v any) any {
	switch val := v.(type) {
	case string:
		return SanitizeString(val)
	case error:
		if val == nil {
			return nil
		}
		return SanitizeString(val.Error())
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, sub := range val {
			if _, sensitive := sensitiveKeys[strings.ToLower(k)]; sensitive {
				out[k] = RedactedMarker
			} else {
				out[k] = sanitizeValue(sub)
			}
		}
		return out
	default:
		return val
	}
}

func (l *Logger) rotateLocked(dateStr string) error {
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	path := filepath.Join(l.dir, LogPrefix+dateStr+LogSuffix)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("ログファイルを開けませんでした: %w", err)
	}
	l.file = f
	l.curDate = dateStr
	return nil
}

// PruneOld removes rotated log files older than RetentionDays (30 days).
func (l *Logger) PruneOld() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dir == "" {
		return nil
	}
	return l.pruneOldLocked(l.clk.Now())
}

func (l *Logger) pruneOldLocked(now time.Time) error {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	cutoff := now.In(clock.JST()).AddDate(0, 0, -RetentionDays)
	cutoffDate := time.Date(cutoff.Year(), cutoff.Month(), cutoff.Day(), 0, 0, 0, 0, clock.JST())

	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasPrefix(name, LogPrefix) || !strings.HasSuffix(name, LogSuffix) {
			continue
		}
		datePart := strings.TrimSuffix(strings.TrimPrefix(name, LogPrefix), LogSuffix)
		t, err := clock.ParseDate(datePart)
		if err != nil {
			continue
		}
		if t.Before(cutoffDate) {
			_ = os.Remove(filepath.Join(l.dir, name))
		}
	}
	return nil
}
