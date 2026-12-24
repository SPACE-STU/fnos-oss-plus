package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Entry is one auditable operation (S3 API call or admin console change).
type Entry struct {
	Time      time.Time `json:"time"`
	Surface   string    `json:"surface"`
	Action    string    `json:"action"`
	Actor     string    `json:"actor,omitempty"`
	Bucket    string    `json:"bucket,omitempty"`
	Key       string    `json:"key,omitempty"`
	VersionID string    `json:"versionId,omitempty"`
	Size      int64     `json:"size,omitempty"`
	Status    int       `json:"status,omitempty"`
}

// Log is an append-only daily JSONL audit trail stored under <dataDir>/audit.
type Log struct {
	mu     sync.Mutex
	dir    string
	logger *slog.Logger
}

func New(dataDir string, logger *slog.Logger) *Log {
	return &Log{dir: filepath.Join(dataDir, "audit"), logger: logger}
}

func (l *Log) path(day time.Time) string {
	return filepath.Join(l.dir, "audit-"+day.UTC().Format("20060102")+".jsonl")
}

// Append writes one entry; failures are logged, never returned, so auditing
// can not break storage operations.
func (l *Log) Append(e Entry) {
	if l == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		if l.logger != nil {
			l.logger.Warn("audit mkdir failed", "error", err)
		}
		return
	}
	f, err := os.OpenFile(l.path(e.Time), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		if l.logger != nil {
			l.logger.Warn("audit open failed", "error", err)
		}
		return
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil && l.logger != nil {
		l.logger.Warn("audit write failed", "error", err)
	}
}

// Query returns the newest entries (up to limit) optionally filtered by bucket.
func (l *Log) Query(limit int, bucket string) []Entry {
	out := []Entry{}
	if l == nil {
		return out
	}
	if limit <= 0 || limit > 5000 {
		limit = 200
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	files, _ := filepath.Glob(filepath.Join(l.dir, "audit-*.jsonl"))
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	for _, name := range files {
		if len(out) >= limit {
			break
		}
		f, err := os.Open(name)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		var dayEntries []Entry
		for sc.Scan() {
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue
			}
			if bucket != "" && e.Bucket != bucket {
				continue
			}
			dayEntries = append(dayEntries, e)
		}
		f.Close()
		for i := len(dayEntries) - 1; i >= 0 && len(out) < limit; i-- {
			out = append(out, dayEntries[i])
		}
	}
	return out
}

// String is a compact one-line description used in tests and logs.
func (e Entry) String() string {
	return fmt.Sprintf("%s %s %s/%s status=%d actor=%s", e.Time.Format(time.RFC3339), e.Action, e.Bucket, e.Key, e.Status, e.Actor)
}
