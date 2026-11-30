package k8s

// Tests for /metrics and /healthz.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
)

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	body, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(body)
}

// After a cycle that binds a 2-pod gang, /metrics shows one cycle and two binds.
func TestMetricsCountACycle(t *testing.T) {
	r, _, _ := runner([]runtime.Object{dgxNode("w1", "rack-a"), dgxNode("w2", "rack-a"),
		ours("t-0", "t", "2", 0), ours("t-1", "t", "2", 0)}...)
	m := &Metrics{}
	r.Metrics = m
	m.SetLeader(true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	r.Run(ctx, time.Hour) // one cycle, then stop
	_, body := get(t, m.Handler(), "/metrics")
	for _, want := range []string{
		"gpu_scheduler_cycles_total 1\n",
		"gpu_scheduler_pods_bound_total 2\n",
		"gpu_scheduler_is_leader 1\n",
		"# TYPE gpu_scheduler_pods_waiting gauge\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q:\n%s", want, body)
		}
	}
}

// /healthz is ok for a follower, ok for a leader that just cycled, and 503 for a
// leader whose last cycle was longer ago than StallAfter.
func TestHealthReportsAStalledLeader(t *testing.T) {
	now := time.Unix(1000, 0)
	m := &Metrics{Now: func() time.Time { return now }}
	if code, _ := get(t, m.Handler(), "/healthz"); code != http.StatusOK {
		t.Errorf("follower: %d, want 200", code)
	}
	m.SetLeader(true)
	if code, _ := get(t, m.Handler(), "/healthz"); code != http.StatusOK {
		t.Errorf("new leader: %d, want 200", code)
	}
	now = now.Add(StallAfter + time.Second)
	if code, body := get(t, m.Handler(), "/healthz"); code != http.StatusServiceUnavailable || !strings.Contains(body, "stalled") {
		t.Errorf("stalled leader: %d %q, want 503 stalled", code, body)
	}
}
