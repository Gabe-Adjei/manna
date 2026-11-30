package k8s

// Metrics and health: a few numbers in Prometheus' text format at /metrics, and a
// liveness check at /healthz. Written by hand to avoid a large dependency for a
// handful of numbers.

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// StallAfter is how long the leader may go without finishing a cycle before
// /healthz reports it unhealthy, so Kubernetes restarts it.
const StallAfter = 30 * time.Second

// Metrics counts what the scheduler does. The zero value is ready to use, and a nil
// *Metrics records nothing, so code can call it unconditionally.
type Metrics struct {
	cycles, cycleErrors, bound, evicted, failures atomic.Int64
	waiting                                       atomic.Int64
	lastCycleMicros                               atomic.Int64 // duration of the last cycle
	lastCycleUnixMilli                            atomic.Int64 // when the last cycle finished
	leader                                        atomic.Bool
	// Now returns the current time; tests replace it.
	Now func() time.Time
}

// cycleDone records a finished cycle: its result, how long it took, and any error.
func (m *Metrics) cycleDone(res Result, took time.Duration, err error) {
	if m == nil {
		return
	}
	m.cycles.Add(1)
	if err != nil {
		m.cycleErrors.Add(1)
	}
	m.bound.Add(int64(res.Bound))
	m.evicted.Add(int64(res.Evicted))
	m.failures.Add(int64(res.Failed))
	m.waiting.Store(int64(res.Waiting))
	m.lastCycleMicros.Store(took.Microseconds())
	m.lastCycleUnixMilli.Store(m.now().UnixMilli())
}

// SetLeader records whether this copy is the leader. A new leader counts as having
// just finished a cycle, so it is not reported stalled before its first one.
func (m *Metrics) SetLeader(leading bool) {
	if m == nil {
		return
	}
	if leading {
		m.lastCycleUnixMilli.Store(m.now().UnixMilli())
	}
	m.leader.Store(leading)
}

// Handler serves /metrics and /healthz.
func (m *Metrics) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", m.serveMetrics)
	mux.HandleFunc("/healthz", m.serveHealth)
	return mux
}

func (m *Metrics) serveMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	leader := 0
	if m.leader.Load() {
		leader = 1
	}
	for _, x := range []struct {
		name, kind, help string
		value            float64
	}{
		{"gpu_scheduler_cycles_total", "counter", "Scheduling cycles run.", float64(m.cycles.Load())},
		{"gpu_scheduler_cycle_errors_total", "counter", "Cycles that failed, e.g. the cluster could not be read.", float64(m.cycleErrors.Load())},
		{"gpu_scheduler_pods_bound_total", "counter", "Pods placed on a node.", float64(m.bound.Load())},
		{"gpu_scheduler_pods_evicted_total", "counter", "Pods evicted by preemption or reclaim.", float64(m.evicted.Load())},
		{"gpu_scheduler_failures_total", "counter", "Binds or evictions that failed.", float64(m.failures.Load())},
		{"gpu_scheduler_pods_waiting", "gauge", "Pods waiting for this scheduler after the last cycle.", float64(m.waiting.Load())},
		{"gpu_scheduler_last_cycle_seconds", "gauge", "How long the last cycle took.", float64(m.lastCycleMicros.Load()) / 1e6},
		{"gpu_scheduler_is_leader", "gauge", "1 if this copy holds the leader Lease and schedules.", float64(leader)},
	} {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %g\n", x.name, x.help, x.name, x.kind, x.name, x.value)
	}
}

// serveHealth answers ok unless this copy leads and has not finished a cycle for
// StallAfter: then its loop is stuck and it should be restarted. Waiting copies
// are always healthy; doing nothing is their job.
func (m *Metrics) serveHealth(w http.ResponseWriter, _ *http.Request) {
	if m.leader.Load() {
		since := m.now().Sub(time.UnixMilli(m.lastCycleUnixMilli.Load()))
		if since > StallAfter {
			http.Error(w, fmt.Sprintf("scheduling loop stalled: no cycle finished for %s", since.Round(time.Second)),
				http.StatusServiceUnavailable)
			return
		}
	}
	fmt.Fprintln(w, "ok")
}

func (m *Metrics) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}
