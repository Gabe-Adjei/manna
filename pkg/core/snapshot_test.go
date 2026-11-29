package core

// Tests for the snapshot: which GPU devices a pod gets, freeing them, cloning, and fit checks.

import (
	"slices"
	"strings"
	"testing"
)

// testNodes is a 2-node, 16-GPU cluster. The nodes differ only in their model label.
func testNodes() []*Node {
	return []*Node{
		{Name: "n1", Rack: "r1", Labels: map[string]string{"model": "h100"}, Capacity: Resources{GPU: 8, MilliCPU: 64000, MemoryMB: 512000}},
		{Name: "n2", Rack: "r1", Labels: map[string]string{"model": "a100"}, Capacity: Resources{GPU: 8, MilliCPU: 64000, MemoryMB: 512000}},
	}
}

// task is a single-pod job asking for gpus GPUs.
func task(id string, gpus int64) *Task {
	return &Task{ID: id, Job: id, Request: Resources{GPU: gpus, MilliCPU: 1000, MemoryMB: 1000}}
}

func TestAssignTakesLowestFreeGPUs(t *testing.T) {
	s := NewSnapshot(testNodes())
	for _, tc := range []struct {
		task string
		gpus int64
		want []int
	}{
		{"a", 3, []int{0, 1, 2}},
		{"b", 2, []int{3, 4}},
	} {
		if err := s.Assign(task(tc.task, tc.gpus), "n1"); err != nil {
			t.Fatal(err)
		}
		p, _ := s.Placement(tc.task)
		if !slices.Equal(p.GPUs, tc.want) {
			t.Errorf("%s got devices %v, want %v", tc.task, p.GPUs, tc.want)
		}
	}
	// Freeing "a" opens a hole at 0-2 that the next task fills first.
	if err := s.Remove("a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Assign(task("c", 4), "n1"); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Placement("c")
	if want := []int{0, 1, 2, 5}; !slices.Equal(p.GPUs, want) {
		t.Errorf("c got devices %v, want %v", p.GPUs, want)
	}
	if got := s.Node("n1").Free().GPU; got != 2 {
		t.Errorf("free GPUs = %d, want 2", got)
	}
}

func TestAssignRejects(t *testing.T) {
	s := NewSnapshot(testNodes())
	if err := s.Assign(task("big", 9), "n1"); err == nil || !strings.Contains(err.Error(), ReasonGPU) {
		t.Errorf("oversized task: err = %v, want %q", err, ReasonGPU)
	}
	if err := s.Assign(task("x", 1), "nope"); err == nil {
		t.Error("unknown node accepted")
	}
	_ = s.Assign(task("x", 1), "n1")
	if err := s.Assign(task("x", 1), "n2"); err == nil {
		t.Error("double placement accepted")
	}
	if err := s.Remove("ghost"); err == nil {
		t.Error("removing unplaced task succeeded")
	}
}

func TestCloneIsIndependent(t *testing.T) {
	s := NewSnapshot(testNodes())
	_ = s.Assign(task("a", 4), "n1")
	c := s.Clone()
	_ = c.Remove("a")
	_ = c.Assign(task("b", 8), "n1")
	if got := s.Node("n1").GPUOwners(); got[0] != "a" || got[7] != "" {
		t.Errorf("original changed after clone edits: %v", got)
	}
	if s.Task("b") != nil {
		t.Error("task added to clone leaked into original")
	}
}

func TestFiltersAndReasons(t *testing.T) {
	s := NewSnapshot(testNodes())
	s.Node("n2").Node.Unschedulable = true
	tk := task("t", 1)
	tk.NodeSelector = map[string]string{"model": "a100"}
	if ok, r := CheckFit(s.Node("n1"), tk); ok || r != ReasonSelector {
		t.Errorf("n1: got (%v, %q), want selector mismatch", ok, r)
	}
	if ok, r := CheckFit(s.Node("n2"), tk); ok || r != ReasonUnschedulable {
		t.Errorf("n2: got (%v, %q), want unschedulable", ok, r)
	}
	if ok, r := ResourcesFit(Resources{GPU: 8, MilliCPU: 10}, Resources{GPU: 1, MilliCPU: 20}); ok || r != ReasonCPU {
		t.Errorf("cpu: got (%v, %q)", ok, r)
	}
	if ok, r := ResourcesFit(Resources{GPU: 8, MilliCPU: 10}, Resources{GPU: 1, MemoryMB: 1}); ok || r != ReasonMemory {
		t.Errorf("mem: got (%v, %q)", ok, r)
	}
	got := SummarizeReasons(4, map[string]int{ReasonGPU: 3, ReasonUnschedulable: 1})
	want := "0/4 nodes are available: 3 Insufficient nvidia.com/gpu, 1 node(s) were unschedulable."
	if got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

func TestSortByPriority(t *testing.T) {
	ts := []*Task{
		{ID: "old-low", Priority: 0, Created: 1},
		{ID: "new-high", Priority: 10, Created: 5},
		{ID: "old-low-2", Priority: 0, Created: 1, Seq: 1},
		{ID: "oldest-low", Priority: 0, Created: 0, Seq: 9},
	}
	SortByPriority(ts)
	var got []string
	for _, x := range ts {
		got = append(got, x.ID)
	}
	if want := []string{"new-high", "oldest-low", "old-low", "old-low-2"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestResourcesMath(t *testing.T) {
	a := Resources{GPU: 2, MilliCPU: 100, MemoryMB: 10}
	if got := a.Scale(3).Sub(a); got != a.Add(a) {
		t.Errorf("3a-a = %v, want %v", got, a.Add(a))
	}
	if !a.LessEqual(a) || a.Add(Resources{GPU: 1}).LessEqual(a) {
		t.Error("LessEqual wrong")
	}
	j := &Job{Tasks: []*Task{task("x", 2), task("y", 6)}}
	if j.GPUs() != 8 {
		t.Errorf("job GPUs = %d", j.GPUs())
	}
}
