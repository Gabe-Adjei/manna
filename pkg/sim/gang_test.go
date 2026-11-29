package sim_test

import (
	"testing"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

func gangEngine(t *testing.T, s sim.Scenario) *sim.Engine {
	t.Helper()
	e, err := sim.New(s.Nodes, s.Jobs, core.NewScheduler())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// The core promise of gang scheduling: no job is ever half placed, in any scenario.
func TestGangNeverStrandsGPUs(t *testing.T) {
	cases := append(sim.Scenarios(), sim.Mixed(7, 120), sim.Mixed(42, 120))
	for _, s := range cases {
		t.Run(s.Name, func(t *testing.T) {
			e := gangEngine(t, s)
			for !e.Done() && e.Now() < 5000 {
				f := e.Step()
				if f.Metrics.StrandedGPUs != 0 || f.Metrics.PartialJobs != 0 {
					t.Fatalf("tick %d: %+v; want nothing stranded", f.Time, f.Metrics)
				}
			}
			if !e.Done() {
				t.Fatalf("did not finish within 5000 ticks")
			}
		})
	}
}

// The baseline deadlocks forever here; with gangs one job runs, then the other.
func TestGangResolvesDeadlock(t *testing.T) {
	s := gangEngine(t, scenario(t, "deadlock")).Run(500)
	if s.Finished != 2 || s.Ticks != 40 {
		t.Errorf("summary = %+v; want both jobs done, back to back, in 40 ticks", s)
	}
}

// The 16-GPU sweep no longer waits behind the half-placed 32-GPU pretrain: it
// backfills into the free GPUs, and pretrain starts once finetune frees its node.
func TestGangLetsSmallJobRunInsteadOfStranding(t *testing.T) {
	e := gangEngine(t, scenario(t, "stranding"))
	var f sim.Frame
	for range 3 {
		f = e.Step()
	}
	state := map[string]sim.JobState{}
	for _, j := range f.Jobs {
		state[j.ID] = j.State
	}
	if state["sweep"] != sim.JobRunning || state["pretrain"] != sim.JobPending {
		t.Errorf("tick 2 states = %v; want sweep running, pretrain pending with no GPUs held", state)
	}
	base := engine(t, scenario(t, "stranding")).Run(500)
	gang := e.Run(500)
	if gang.Utilization <= base.Utilization || gang.MeanWait >= base.MeanWait {
		t.Errorf("gang %+v\nbase %+v\nwant higher utilization and lower mean wait", gang, base)
	}
}

// Gang scheduling alone does not fix fragmentation: node choice still spreads.
// This pins the honest before-state that GPU bin-packing must improve.
func TestGangAloneStillFragments(t *testing.T) {
	e := gangEngine(t, scenario(t, "fragmentation"))
	var f sim.Frame
	for range 6 {
		f = e.Step()
	}
	if f.Metrics.FragmentedGPUs != 20 {
		t.Errorf("tick 5: %+v; want 20 fragmented free GPUs (bin-packing not yet in)", f.Metrics)
	}
}
