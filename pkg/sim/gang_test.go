package sim_test

// Scenario-level tests for gpu-scheduler: it never strands a GPU, resolves the
// deadlock, lets small jobs backfill, and packing fixes fragmentation.

import (
	"testing"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// gangEngine builds a simulator for s driven by gpu-scheduler.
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

// Packing puts the twelve 1-GPU inference pods on as few machines as possible,
// so two machines stay whole and the 2x8 training job starts the moment it
// arrives at tick 5 instead of waiting for inference to end.
func TestPackingFixesFragmentation(t *testing.T) {
	e := gangEngine(t, scenario(t, "fragmentation"))
	var f sim.Frame
	for range 6 {
		f = e.Step()
	}
	for _, j := range f.Jobs {
		if j.ID == "train" && j.State != sim.JobRunning {
			t.Errorf("tick 5: train is %s, want running on two whole machines", j.State)
		}
	}
	var whole int
	for _, n := range f.Nodes {
		inference := 0
		for _, g := range n.GPUs {
			if g != "" && g != "train" {
				inference++
			}
		}
		if inference == 0 {
			whole++
		}
	}
	if whole != 2 {
		t.Errorf("tick 5: %d machines free of inference, want 2 (inference packed onto the other two)", whole)
	}
}

// With node choice set back to Spread, gang scheduling alone still fragments:
// the inference pods land 3 per machine and no machine has 8 free.
func TestSpreadStillFragments(t *testing.T) {
	s := scenario(t, "fragmentation")
	e, err := sim.New(s.Nodes, s.Jobs, &core.Scheduler{NodeChoice: core.Spread})
	if err != nil {
		t.Fatal(err)
	}
	var f sim.Frame
	for range 6 {
		f = e.Step()
	}
	if f.Metrics.FragmentedGPUs != 20 {
		t.Errorf("tick 5: %+v; want 20 fragmented free GPUs", f.Metrics)
	}
}

// teamAvgWait is the average wait of one team's jobs in a finished run.
func teamAvgWait(t *testing.T, e *sim.Engine, team string) int64 {
	t.Helper()
	var sum, n int64
	for _, r := range e.JobResults() {
		if r.Queue == team && r.Wait >= 0 {
			sum += r.Wait
			n++
		}
	}
	if n == 0 {
		t.Fatalf("no %s jobs started", team)
	}
	return sum / n
}

// When team-b floods the cluster, fair share lets team-a's jobs go first as GPUs
// free up, because team-a is owed its half. Without it, team-a queues behind all
// of team-b's batch jobs.
func TestFairShareStopsAFloodingTeamLockingOthersOut(t *testing.T) {
	s := scenario(t, "noisy-neighbor")
	run := func(p core.Policy) *sim.Engine {
		e, err := sim.New(s.Nodes, s.Jobs, p)
		if err != nil {
			t.Fatal(err)
		}
		if sum := e.Run(5000); sum.Finished != len(s.Jobs) {
			t.Fatalf("summary = %+v, want every job finished", sum)
		}
		return e
	}
	off := teamAvgWait(t, run(&core.Scheduler{IgnoreTeams: true}), "team-a")
	on := teamAvgWait(t, run(core.NewScheduler()), "team-a")
	if off < 300 || on > 100 {
		t.Errorf("team-a avg wait: %d without fair share, %d with; want >300 without and <100 with", off, on)
	}
}

// An urgent high-priority job arrives while two low-priority batch jobs fill the
// cluster. The default scheduler preempts single pods and strands the rest of a
// batch job; gpu-scheduler evicts exactly one whole batch job (both of its pods),
// strands nothing, and the urgent job starts the next tick.
func TestPreemptionEvictsOneWholeJobForTheUrgentOne(t *testing.T) {
	s := scenario(t, "urgent")
	e := gangEngine(t, s)
	sum := e.Run(5000)
	if sum.Evictions != 2 || sum.StrandedGPUTicks != 0 || sum.Finished != 3 {
		t.Errorf("summary = %+v; want 2 pods (one job) evicted, nothing stranded, all finished", sum)
	}
	for _, r := range e.JobResults() {
		if r.ID == "urgent" && r.Wait > 1 {
			t.Errorf("urgent waited %d ticks, want at most 1", r.Wait)
		}
	}
	base := engine(t, s).Run(5000)
	if base.StrandedGPUTicks == 0 {
		t.Errorf("baseline summary = %+v; want it to strand GPUs by evicting single pods", base)
	}
}

// Team-b borrows the whole cluster with long jobs; team-a is owed half. Reclaim
// evicts just enough of team-b's jobs (two of four) for team-a's 2x8 job to start
// the next tick, instead of after team-b's jobs finish.
func TestReclaimReturnsBorrowedGPUsRightAway(t *testing.T) {
	s := scenario(t, "reclaim")
	e := gangEngine(t, s)
	sum := e.Run(5000)
	if sum.Evictions != 2 || sum.StrandedGPUTicks != 0 || sum.Finished != len(s.Jobs) {
		t.Errorf("summary = %+v; want two pods evicted, nothing stranded, all finished", sum)
	}
	if w := teamAvgWait(t, e, "team-a"); w > 1 {
		t.Errorf("team-a waited %d ticks, want at most 1", w)
	}
}
