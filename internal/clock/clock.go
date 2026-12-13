package clock

import (
	"fmt"
	"sync"
	"time"
	_ "time/tzdata"
)

var jstLoc *time.Location

func init() {
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		// Fallback to fixed +09:00 zone if tzdata somehow fails
		loc = time.FixedZone("JST", 9*60*60)
	}
	jstLoc = loc
}

// JST returns the Asia/Tokyo time.Location.
func JST() *time.Location {
	return jstLoc
}

// Clock abstracts wall-clock time so tests can inject deterministic JST timestamps.
type Clock interface {
	Now() time.Time
	Today() string
	NowRFC3339() string
}

// RealClock returns current time in JST.
type RealClock struct{}

func NewReal() *RealClock {
	return &RealClock{}
}

func (c *RealClock) Now() time.Time {
	return time.Now().In(jstLoc)
}

func (c *RealClock) Today() string {
	return c.Now().Format("2006-01-02")
}

func (c *RealClock) NowRFC3339() string {
	return c.Now().Format(time.RFC3339)
}

// FixedClock returns a fixed controllable time in JST for testing (concurrency-safe).
type FixedClock struct {
	mu sync.RWMutex
	t  time.Time
}

func NewFixed(t time.Time) *FixedClock {
	return &FixedClock{t: t.In(jstLoc)}
}

func (c *FixedClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t.In(jstLoc)
}

func (c *FixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d).In(jstLoc)
}

func (c *FixedClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.t.In(jstLoc)
}

func (c *FixedClock) Today() string {
	return c.Now().Format("2006-01-02")
}

func (c *FixedClock) NowRFC3339() string {
	return c.Now().Format(time.RFC3339)
}

// ParseDate parses YYYY-MM-DD strictly in JST (00:00:00+09:00).
func ParseDate(s string) (time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", s, jstLoc)
	if err != nil {
		return time.Time{}, fmt.Errorf("日付の形式が不正です (%q): %w", s, err)
	}
	if t.Format("2006-01-02") != s {
		return time.Time{}, fmt.Errorf("存在しない日付です (%q)", s)
	}
	return t, nil
}

// DaysUntil calculates (targetDate - baseDate) in calendar days (JST).
func DaysUntil(baseDate, targetDate string) (int, error) {
	b, err := ParseDate(baseDate)
	if err != nil {
		return 0, err
	}
	t, err := ParseDate(targetDate)
	if err != nil {
		return 0, err
	}
	return int(t.Sub(b).Hours() / 24), nil
}
