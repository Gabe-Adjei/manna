package baseline

// Tests that the baseline behaves like the real kube-scheduler: one pod at a time,
// GPUs not scored, ties broken at random, and default preemption.

import (
	"strings"
	"testing"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// cluster is an empty 2-rack, 4-node, 32-GPU cluster.
func cluster() *core.Snapshot { return core.NewSnapshot(sim.DGXCluster(2, 2)) }

// pod is a single-pod job with the given GPUs, priority and creation order.
func pod(id string, gpus int64, prio int32, seq int64) *core.Task {
	return &core.Task{ID: id, Job: id, Priority: prio, Request: sim.PerGPU(gpus), Seq: seq}
}

// apply carries out a scheduling decision on s, the way the simulator would, so a
// test can run several cycles in a row.
func apply(t *testing.T, s *core.Snapshot, d core.Decision, pending []*core.Task) {
	t.Helper()
	byID := map[string]*core.Task{}
	for _, p := range pending {
		byID[p.ID] = p
	}
	for _, id := range d.Evictions {
		if err := s.Remove(id); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range d.Bindings {
		if err := s.Assign(byID[b.TaskID], b.Node); err != nil {
			t.Fatal(err)
		}
	}
}

// The default scheduler spreads: four 1-GPU pods land on four different nodes,
// because LeastAllocated prefers the emptiest node. This is what fragments GPUs.
func TestSpreadsAcrossNodes(t *testing.T) {
	for seed := range uint64(20) {
		s := cluster()
		var pending []*core.Task
		for i := range 4 {
			pending = append(pending, pod(string(rune('a'+i)), 1, 0, int64(i)))
		}
		d := NewKubeDefault(seed).Schedule(s, pending, nil)
		nodes := map[string]bool{}
		for _, b := range d.Bindings {
			nodes[b.Node] = true
		}
		if len(d.Bindings) != 4 || len(nodes) != 4 {
			t.Fatalf("seed %d: %d bindings on %d nodes, want 4 on 4", seed, len(d.Bindings), len(nodes))
		}
	}
}

// No gang awareness: a 4-pod job gets 3 pods placed when only 3 nodes are free.
func TestPlacesPartialJob(t *testing.T) {
	s := cluster()
	_ = s.Assign(pod("busy", 8, 0, 0), "dgx-a1")
	var job []*core.Task
	for i := range 4 {
		p := pod("train-"+string(rune('0'+i)), 8, 0, int64(i))
		p.Job = "train"
		job = append(job, p)
	}
	d := NewKubeDefault(1).Schedule(s, job, nil)
	if len(d.Bindings) != 3 || len(d.Pending) != 1 {
		t.Fatalf("got %d bound / %d pending, want 3 / 1", len(d.Bindings), len(d.Pending))
	}
	if r := d.Pending["train-3"]; !strings.Contains(r, "4 Insufficient nvidia.com/gpu") {
		t.Errorf("reason = %q", r)
	}
}

func TestHigherPriorityGoesFirst(t *testing.T) {
	s := core.NewSnapshot(sim.DGXCluster(1, 1))
	low := pod("low", 8, 0, 0)
	high := pod("high", 8, 100, 1)
	d := NewKubeDefault(1).Schedule(s, []*core.Task{low, high}, nil)
	if len(d.Bindings) != 1 || d.Bindings[0].TaskID != "high" {
		t.Fatalf("bindings = %v, want only high", d.Bindings)
	}
}

func TestPreemptsCheapestVictims(t *testing.T) {
	s := core.NewSnapshot(sim.DGXCluster(1, 2)) // dgx-a1, dgx-a2
	// a1: two low-priority 4-GPU pods. a2: one mid-priority 8-GPU pod.
	_ = s.Assign(pod("low-1", 4, 0, 0), "dgx-a1")
	_ = s.Assign(pod("low-2", 4, 0, 1), "dgx-a1")
	_ = s.Assign(pod("mid", 8, 50, 2), "dgx-a2")

	urgent := pod("urgent", 8, 100, 3)
	tail := pod("tail", 4, 0, 4) // must not grab the space urgent is waiting for
	pending := []*core.Task{urgent, tail}
	d := NewKubeDefault(1).Schedule(s, pending, nil)

	if len(d.Evictions) != 2 {
		t.Fatalf("evictions = %v, want low-1 and low-2 (lowest max priority)", d.Evictions)
	}
	for _, v := range d.Evictions {
		if !strings.HasPrefix(v, "low") {
			t.Errorf("evicted %s, want only low-priority pods", v)
		}
	}
	if len(d.Bindings) != 0 {
		t.Errorf("bindings = %v; preemptor waits a cycle and tail must not steal its space", d.Bindings)
	}
	apply(t, s, d, pending)
	d = NewKubeDefault(1).Schedule(s, pending, nil)
	if len(d.Bindings) != 1 || d.Bindings[0] != (core.Binding{TaskID: "urgent", Node: "dgx-a1"}) {
		t.Errorf("next cycle bindings = %v, want urgent on dgx-a1", d.Bindings)
	}
}

func TestReprievesVictimsItCanKeep(t *testing.T) {
	s := core.NewSnapshot(sim.DGXCluster(1, 1))
	_ = s.Assign(pod("keep", 4, 10, 0), "dgx-a1")
	_ = s.Assign(pod("evict", 4, 0, 1), "dgx-a1")
	d := NewKubeDefault(1).Schedule(s, []*core.Task{pod("p", 4, 100, 2)}, nil)
	if len(d.Evictions) != 1 || d.Evictions[0] != "evict" {
		t.Errorf("evictions = %v, want just the lower-priority victim", d.Evictions)
	}
}

func TestNoPreemptionAtEqualPriority(t *testing.T) {
	s := core.NewSnapshot(sim.DGXCluster(1, 1))
	_ = s.Assign(pod("running", 8, 0, 0), "dgx-a1")
	d := NewKubeDefault(1).Schedule(s, []*core.Task{pod("p", 8, 0, 1)}, nil)
	if len(d.Evictions) != 0 || len(d.Bindings) != 0 || d.Pending["p"] == "" {
		t.Errorf("decision = %+v, want p pending with a reason", d)
	}
}

func TestSelectorMismatchIsNotPreempted(t *testing.T) {
	s := core.NewSnapshot(sim.DGXCluster(1, 1))
	_ = s.Assign(pod("running", 8, 0, 0), "dgx-a1")
	p := pod("p", 8, 100, 1)
	p.NodeSelector = map[string]string{"node.gpu-scheduler.io/gpu-model": "B200"}
	d := NewKubeDefault(1).Schedule(s, []*core.Task{p}, nil)
	if len(d.Evictions) != 0 {
		t.Errorf("evicted %v for a pod that can never fit", d.Evictions)
	}
	if !strings.Contains(d.Pending["p"], core.ReasonSelector) {
		t.Errorf("reason = %q", d.Pending["p"])
	}
}

func TestScheduleDoesNotMutateSnapshot(t *testing.T) {
	s := cluster()
	NewKubeDefault(1).Schedule(s, []*core.Task{pod("a", 8, 0, 0)}, nil)
	if s.Task("a") != nil {
		t.Error("Schedule modified the caller's snapshot")
	}
}
