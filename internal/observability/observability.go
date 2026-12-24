// Package observability provides health endpoints and Prometheus metrics.
package observability

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type statusKey struct {
	Method string
	Route  string
	Status int
}

// Metrics holds counters for the S3 and admin HTTP surfaces.
type Metrics struct {
	Start time.Time

	mu         sync.Mutex
	requests   map[statusKey]uint64
	durations  map[string]float64
	durationNs map[string]uint64
	errors     map[string]uint64

	s3Requests    atomic.Uint64
	s3Errors      atomic.Uint64
	adminRequests atomic.Uint64
	uploadBytes   atomic.Uint64
}

func NewMetrics() *Metrics {
	return &Metrics{
		Start:      time.Now(),
		requests:   map[statusKey]uint64{},
		durations:  map[string]float64{},
		durationNs: map[string]uint64{},
		errors:     map[string]uint64{},
	}
}

// Observe records one completed request for the given surface ("s3" or "admin").
func (m *Metrics) Observe(surface, method, route string, status int, d time.Duration) {
	if route == "" {
		route = "other"
	}
	m.mu.Lock()
	m.requests[statusKey{method, route, status}]++
	m.durations[surface] += d.Seconds()
	m.durationNs[surface] += uint64(d.Nanoseconds())
	m.mu.Unlock()
	if surface == "s3" {
		m.s3Requests.Add(1)
		if status >= 400 {
			m.s3Errors.Add(1)
		}
	} else {
		m.adminRequests.Add(1)
	}
}

// AddUploadBytes counts object bytes written through S3.
func (m *Metrics) AddUploadBytes(n int64) {
	if n > 0 {
		m.uploadBytes.Add(uint64(n))
	}
}

func (m *Metrics) Counter(name string) {
	m.mu.Lock()
	m.errors[name]++
	m.mu.Unlock()
}

func escapeLabel(v string) string {
	v = strings.ReplaceAll(v, "\\", "\\\\")
	v = strings.ReplaceAll(v, "\"", "\\\"")
	v = strings.ReplaceAll(v, "\n", "\\n")
	return v
}

// WritePrometheus renders the metrics in Prometheus text exposition format.
func (m *Metrics) WritePrometheus(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	b.WriteString("# HELP fnososs_uptime_seconds Process uptime in seconds.\n")
	b.WriteString("# TYPE fnososs_uptime_seconds gauge\n")
	fmt.Fprintf(&b, "fnososs_uptime_seconds %.3f\n", time.Since(m.Start).Seconds())
	fmt.Fprintf(&b, "# HELP fnososs_s3_requests_total Total S3 requests.\n# TYPE fnososs_s3_requests_total counter\nfnososs_s3_requests_total %d\n", m.s3Requests.Load())
	fmt.Fprintf(&b, "# HELP fnososs_s3_errors_total S3 requests with status >= 400.\n# TYPE fnososs_s3_errors_total counter\nfnososs_s3_errors_total %d\n", m.s3Errors.Load())
	fmt.Fprintf(&b, "# HELP fnososs_admin_requests_total Total admin console requests.\n# TYPE fnososs_admin_requests_total counter\nfnososs_admin_requests_total %d\n", m.adminRequests.Load())
	fmt.Fprintf(&b, "# HELP fnososs_uploaded_bytes_total Total object bytes written via S3.\n# TYPE fnososs_uploaded_bytes_total counter\nfnososs_uploaded_bytes_total %d\n", m.uploadBytes.Load())

	m.mu.Lock()
	keys := make([]statusKey, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.Route != b.Route {
			return a.Route < b.Route
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		return a.Status < b.Status
	})
	b.WriteString("# HELP fnososs_http_requests_total HTTP requests by method, route and status.\n# TYPE fnososs_http_requests_total counter\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "fnososs_http_requests_total{method=\"%s\",route=\"%s\",status=\"%d\"} %d\n",
			escapeLabel(k.Method), escapeLabel(k.Route), k.Status, m.requests[k])
	}
	surfaces := make([]string, 0, len(m.durations))
	for s := range m.durations {
		surfaces = append(surfaces, s)
	}
	sort.Strings(surfaces)
	b.WriteString("# HELP fnososs_http_request_duration_seconds_sum Sum of request durations.\n# TYPE fnososs_http_request_duration_seconds_sum counter\n")
	for _, s := range surfaces {
		fmt.Fprintf(&b, "fnososs_http_request_duration_seconds_sum{surface=\"%s\"} %.6f\n", escapeLabel(s), m.durations[s])
	}
	b.WriteString("# HELP fnososs_http_request_duration_seconds_count Number of timed requests.\n# TYPE fnososs_http_request_duration_seconds_count counter\n")
	for _, s := range surfaces {
		count := uint64(0)
		for k, v := range m.requests {
			_ = k
			_ = v
		}
		_ = count
		fmt.Fprintf(&b, "fnososs_http_request_duration_seconds_count{surface=\"%s\"} %d\n", escapeLabel(s), m.durationCount(s))
	}
	names := make([]string, 0, len(m.errors))
	for n := range m.errors {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "fnososs_events_total{name=\"%s\"} %d\n", escapeLabel(n), m.errors[n])
	}
	m.mu.Unlock()
	_, _ = w.Write([]byte(b.String()))
}

func (m *Metrics) durationCount(surface string) uint64 {
	var n uint64
	for k, v := range m.requests {
		if (surface == "s3" && strings.HasPrefix(k.Route, "s3:")) || (surface == "admin" && strings.HasPrefix(k.Route, "admin:")) {
			n += v
		}
	}
	return n
}

// Register mounts /healthz, /readyz and /metrics on the given mux. ready is
// called by /readyz to confirm storage is usable.
func Register(mux *http.ServeMux, m *Metrics, surface string, ready func() error) {
	if surface == "admin" {
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "service": "fnos-oss-admin"})
		})
		mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if ready != nil {
				if err := ready(); err != nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					_ = json.NewEncoder(w).Encode(map[string]string{"status": "not ready", "error": err.Error()})
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
		})
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
			m.WritePrometheus(w)
		})
	}
}

// Instrument wraps a handler, recording latency and status. routeFn maps the
// request to a low-cardinality route label.
func Instrument(m *Metrics, surface string, next http.Handler, routeFn func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		route := surface + ":other"
		if routeFn != nil {
			if v := routeFn(r); v != "" {
				route = surface + ":" + v
			}
		}
		m.Observe(surface, r.Method, route, rec.status, time.Since(start))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.written {
		s.status = code
		s.written = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	s.written = true
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ParseBytes is a helper for quota input: accepts plain integers (bytes) or
// human suffixes K/M/G/T (binary multiples).
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	mult := int64(1)
	upper := strings.ToUpper(s)
	for _, suffix := range []struct {
		s string
		m int64
	}{{"TIB", 1 << 40}, {"TB", 1 << 40}, {"T", 1 << 40}, {"GIB", 1 << 30}, {"GB", 1 << 30}, {"G", 1 << 30}, {"MIB", 1 << 20}, {"MB", 1 << 20}, {"M", 1 << 20}, {"KIB", 1 << 10}, {"KB", 1 << 10}, {"K", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(upper, suffix.s) {
			mult = suffix.m
			upper = strings.TrimSpace(upper[:len(upper)-len(suffix.s)])
			break
		}
	}
	n, err := strconv.ParseInt(upper, 10, 64)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("negative value")
	}
	return n * mult, nil
}
