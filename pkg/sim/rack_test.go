package sim_test

// Tests for the cross-rack penalty: jobs split across racks run slower, and
// utilization counts useful work rather than busy time.

import (
	"testing"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// placeOn is a test policy that binds each pending pod to a fixed node.
type placeOn map[string]string

// Name implements core.Policy.
func (placeOn) Name() string { return "fixed" }

// Schedule binds every pending pod to the node the test chose for it.
func (p placeOn) Schedule(_ *core.Snapshot, pending []*core.Task, _ map[string]*core.Job) core.Decision {
	d := core.Decision{Pending: map[string]string{}}
	for _, t := range pending {
		d.Bindings = append(d.Bindings, core.Binding{TaskID: t.ID, Node: p[t.ID]})
	}
	return d
}

// runFor places a 2x8 job of 40 ticks on the given nodes and returns how many
// ticks it took and the run's utilization.
func runFor(t *testing.T, penalty float64, nodeA, nodeB string) (ticks int64, util float64) {
	t.Helper()
	job := sim.JobSpec{ID: "train", Pods: 2, PerPod: sim.PerGPU(8), Duration: 40}
	e, err := sim.New(sim.DGXCluster(2, 2), []sim.JobSpec{job}, placeOn{"train-0": nodeA, "train-1": nodeB})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetCrossRackPenalty(penalty); err != nil {
		t.Fatal(err)
	}
	s := e.Run(1000)
	return s.Ticks, s.Utilization
}

func TestCrossRackPenaltySlowsSplitJobsOnly(t *testing.T) {
	for _, tc := range []struct {
		name         string
		penalty      float64
		nodeA, nodeB string
		wantTicks    int64
	}{
		{"one rack, no penalty", 0, "dgx-a1", "dgx-a2", 40},
		{"two racks, no penalty", 0, "dgx-a1", "dgx-b1", 40},
		{"one rack, penalty 0.2", 0.2, "dgx-a1", "dgx-a2", 40},
		{"two racks, penalty 0.2", 0.2, "dgx-a1", "dgx-b1", 50}, // 40 / 0.8
		{"two racks, penalty 0.5", 0.5, "dgx-a1", "dgx-b1", 80}, // 40 / 0.5
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := runFor(t, tc.penalty, tc.nodeA, tc.nodeB); got != tc.wantTicks {
				t.Errorf("took %d ticks, want %d", got, tc.wantTicks)
			}
		})
	}
}

// A slowed job keeps 16 GPUs busy for 50 ticks but does only 40 ticks of work,
// so utilization must count the work (16x40), not the busy time (16x50).
func TestUtilizationCountsUsefulWorkNotBusyTime(t *testing.T) {
	_, same := runFor(t, 0.2, "dgx-a1", "dgx-a2")
	_, split := runFor(t, 0.2, "dgx-a1", "dgx-b1")
	// Useful work is 16 GPUs x 40 ticks either way; the split run is just longer.
	if wantSame, wantSplit := 16.0*40/(32*40), 16.0*40/(32*50); !near(same, wantSame) || !near(split, wantSplit) {
		t.Errorf("utilization same-rack %.4f (want %.4f), split %.4f (want %.4f)", same, wantSame, split, wantSplit)
	}
}

func TestCrossRackPenaltyRejectsBadValues(t *testing.T) {
	e, err := sim.New(sim.DGXCluster(1, 1), nil, placeOn{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []float64{-0.1, 1, 2} {
		if e.SetCrossRackPenalty(p) == nil {
			t.Errorf("penalty %v accepted", p)
		}
	}
}

// near reports whether two floats are equal up to rounding error.
func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// Each eviction costs the job up to the set number of ticks of progress, once per
// eviction however many pods go, and the lost work comes out of utilization.
func TestEvictionCostLosesRecentWork(t *testing.T) {
	s := scenario(t, "urgent")
	run := func(cost int64) sim.Summary {
		e, err := sim.New(s.Nodes, s.Jobs, core.NewScheduler())
		if err != nil {
			t.Fatal(err)
		}
		if err := e.SetEvictionCost(cost); err != nil {
			t.Fatal(err)
		}
		return e.Run(5000)
	}
	free, costly := run(0), run(5)
	// batch-a (2x8) is evicted once at tick 10, having done 10 ticks: it loses 5.
	if free.LostGPUTicks != 0 || costly.LostGPUTicks != 16*5 {
		t.Errorf("lost GPU-ticks: %d with no cost, %d with cost 5; want 0 and 80", free.LostGPUTicks, costly.LostGPUTicks)
	}
	if costly.Ticks <= free.Ticks || costly.Utilization >= free.Utilization {
		t.Errorf("free %+v\ncostly %+v\nwant the costly run longer and less utilized", free, costly)
	}
}
