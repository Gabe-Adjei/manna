package sim_test

// Tests for the simulator using the default-scheduler baseline: it deadlocks,
// strands GPUs and fragments as expected, runs deterministically, reports
// consistent metrics, and flags deadlocked runs.

import (
	"testing"

	"github.com/gabeadjei/gpu-scheduler/pkg/baseline"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// scenario returns the built-in scenario with the given name, failing the test if missing.
func scenario(t *testing.T, name string) sim.Scenario {
	t.Helper()
	for _, s := range sim.Scenarios() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no scenario %q", name)
	return sim.Scenario{}
}

// engine builds a simulator for s driven by the default-scheduler baseline.
func engine(t *testing.T, s sim.Scenario) *sim.Engine {
	t.Helper()
	e, err := sim.NewForScenario(s, baseline.NewKubeDefault(1))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// Interleaved pod creation splits the cluster between two jobs that each need
// three nodes. Neither can finish placing, and equal priority means no preemption.
func TestBaselineDeadlocks(t *testing.T) {
	e := engine(t, scenario(t, "deadlock"))
	var f sim.Frame
	for range 200 {
		f = e.Step()
	}
	if f.Metrics.PartialJobs != 2 || f.Metrics.StrandedGPUs != 32 || f.Metrics.DoneJobs != 0 {
		t.Errorf("after 200 ticks: %+v; want both jobs partial holding all 32 GPUs", f.Metrics)
	}
	if s := e.Summary(); s.Utilization != 0 || s.NeverRan != 2 {
		t.Errorf("summary = %+v, want zero useful work", s)
	}
}

func TestBaselineStrandsGPUs(t *testing.T) {
	e := engine(t, scenario(t, "stranding"))
	var at3 sim.Frame
	for range 3 {
		at3 = e.Step()
	}
	m := at3.Metrics
	if m.StrandedGPUs != 24 || m.PartialJobs != 1 {
		t.Errorf("tick 2: %+v; want pretrain holding 24 idle GPUs", m)
	}
	for _, j := range at3.Jobs {
		if j.ID == "sweep" && j.State != sim.JobPending {
			t.Errorf("sweep state = %s, want pending behind stranded GPUs", j.State)
		}
	}
	s := e.Run(500)
	if s.Finished != 3 || s.StrandedGPUTicks == 0 {
		t.Errorf("summary = %+v; want all finished with stranded time recorded", s)
	}
}

func TestBaselineFragments(t *testing.T) {
	e := engine(t, scenario(t, "fragmentation"))
	var f sim.Frame
	for range 6 {
		f = e.Step()
	}
	if f.Metrics.FreeGPUs != 20 || f.Metrics.FragmentedGPUs != 20 {
		t.Errorf("tick 5: %+v; want 20 free GPUs, all fragmented", f.Metrics)
	}
	for _, n := range f.Nodes {
		used := 0
		for _, g := range n.GPUs {
			if g != "" {
				used++
			}
		}
		if used != 3 {
			t.Errorf("%s has %d GPUs used, want 3 (inference spread evenly)", n.Name, used)
		}
	}
	s := e.Run(500)
	if s.P95Wait < 50 {
		t.Errorf("training waited %d ticks at p95, want it stuck until inference ends", s.P95Wait)
	}
}

func TestMixedRunsToCompletionDeterministically(t *testing.T) {
	a := engine(t, sim.Mixed(7, 40)).Run(5000)
	b := engine(t, sim.Mixed(7, 40)).Run(5000)
	if a != b {
		t.Errorf("same seed, different results:\n%+v\n%+v", a, b)
	}
	if a.Jobs != 40 || a.Utilization <= 0 || a.Utilization > 1 {
		t.Errorf("summary = %+v", a)
	}
}

func TestFramesAreConsistent(t *testing.T) {
	e := engine(t, sim.Mixed(3, 40))
	for !e.Done() && e.Now() < 5000 {
		f := e.Step()
		m := f.Metrics
		var held int64
		for _, n := range f.Nodes {
			for _, g := range n.GPUs {
				if g != "" {
					held++
				}
			}
		}
		if held != m.AllocatedGPUs || m.ActiveGPUs+m.StrandedGPUs != m.AllocatedGPUs ||
			m.AllocatedGPUs+m.FreeGPUs != m.TotalGPUs || m.FragmentedGPUs > m.FreeGPUs {
			t.Fatalf("tick %d: inconsistent metrics %+v (GPUs held on grid: %d)", f.Time, m, held)
		}
	}
}

func TestNewRejectsBadSpecs(t *testing.T) {
	nodes := sim.DGXCluster(1, 1)
	ok := sim.JobSpec{ID: "a", Pods: 1, PerPod: sim.PerGPU(1), Duration: 1}
	if _, err := sim.New(nodes, []sim.JobSpec{ok, ok}, baseline.NewKubeDefault(1)); err == nil {
		t.Error("duplicate IDs accepted")
	}
	bad := ok
	bad.Pods = 0
	if _, err := sim.New(nodes, []sim.JobSpec{bad}, baseline.NewKubeDefault(1)); err == nil {
		t.Error("zero pods accepted")
	}
}

// A deadlocked run must say so and stop, not spin until maxTicks, and its jobs
// must show as never started rather than vanish from the results.
func TestRunReportsDeadlock(t *testing.T) {
	e := engine(t, scenario(t, "deadlock"))
	s := e.Run(100000)
	if !s.Stuck || s.Ticks > 5 || s.NeverRan != 2 {
		t.Errorf("summary = %+v; want stuck within a few ticks with both jobs never run", s)
	}
	for _, r := range e.JobResults() {
		if r.Wait != -1 || r.StartRacks != 0 {
			t.Errorf("%s: %+v; want never started", r.ID, r)
		}
	}
}

func TestFinishedRunIsNotStuck(t *testing.T) {
	e := engine(t, scenario(t, "stranding"))
	if s := e.Run(1000); s.Stuck || s.Finished != 3 {
		t.Errorf("summary = %+v", s)
	}
	for _, r := range e.JobResults() {
		if r.Wait < 0 || r.StartRacks < 1 {
			t.Errorf("%s: %+v; want a wait and the racks it started on", r.ID, r)
		}
	}
}

// The baseline model must behave like the real default scheduler. Checked on a kind
// cluster (hack/validate-baseline.sh): two 3x8 Jobs submitted together do not
// deadlock, because the Job controller creates one job's pods after the other's, so
// one job runs and the other strands 8 GPUs. Created alternately, they deadlock.
func TestBaselineMatchesTheRealClusterOnSimultaneousJobs(t *testing.T) {
	s := scenario(t, "deadlock")
	for _, tc := range []struct {
		interleaved      bool
		running, partial int
		stranded         int64
	}{
		{interleaved: false, running: 1, partial: 1, stranded: 8},
		{interleaved: true, running: 0, partial: 2, stranded: 32},
	} {
		s.InterleavedPods = tc.interleaved
		e, err := sim.NewForScenario(s, baseline.NewKubeDefault(1))
		if err != nil {
			t.Fatal(err)
		}
		f := e.Step()
		m := f.Metrics
		if m.RunningJobs != tc.running || m.PartialJobs != tc.partial || m.StrandedGPUs != tc.stranded {
			t.Errorf("interleaved=%v: %+v; want %d running, %d half-placed, %d GPUs stranded",
				tc.interleaved, m, tc.running, tc.partial, tc.stranded)
		}
	}
}
