package admin

import (
	"fnososs/internal/s3"
	"sync"
	"time"
)

type Activity struct {
	mu      sync.Mutex
	entries []s3.AccessLog
	max     int
}

func NewActivity(max int) *Activity { return &Activity{max: max} }

func (a *Activity) Add(e s3.AccessLog) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
	if len(a.entries) > a.max {
		a.entries = a.entries[len(a.entries)-a.max:]
	}
}

func (a *Activity) List(limit int) []s3.AccessLog {
	a.mu.Lock()
	defer a.mu.Unlock()
	if limit <= 0 || limit > len(a.entries) {
		limit = len(a.entries)
	}
	out := make([]s3.AccessLog, 0, limit)
	for i := len(a.entries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, a.entries[i])
	}
	return out
}

func (a *Activity) CountLast(d time.Duration) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := time.Now().Add(-d)
	n := 0
	for i := len(a.entries) - 1; i >= 0; i-- {
		if a.entries[i].Time.Before(cutoff) {
			break
		}
		n++
	}
	return n
}

// ProxyEvent is one lifecycle event of the built-in HTTPS entry point. Unlike
// an access log it never contains individual requests: the proxy page only
// answers "did it start, which certificate is loaded, and did it fail?".
type ProxyEvent struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Detail  string    `json:"detail,omitempty"`
}

// ProxyLog keeps the newest lifecycle events in memory. It is deliberately
// small: a restart clears it, which matches how the entry point itself works.
type ProxyLog struct {
	mu      sync.Mutex
	entries []ProxyEvent
	max     int
}

func NewProxyLog(max int) *ProxyLog {
	if max <= 0 {
		max = 100
	}
	return &ProxyLog{max: max}
}

func (p *ProxyLog) Add(level, message, detail string) {
	if p == nil {
		return
	}
	if level != "ok" && level != "warn" && level != "err" {
		level = "ok"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.entries = append(p.entries, ProxyEvent{
		Time: time.Now(), Level: level, Message: message, Detail: detail,
	})
	if len(p.entries) > p.max {
		p.entries = p.entries[len(p.entries)-p.max:]
	}
}

func (p *ProxyLog) List(limit int) []ProxyEvent {
	if p == nil {
		return []ProxyEvent{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if limit <= 0 || limit > len(p.entries) {
		limit = len(p.entries)
	}
	out := make([]ProxyEvent, 0, limit)
	for i := len(p.entries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, p.entries[i])
	}
	return out
}
