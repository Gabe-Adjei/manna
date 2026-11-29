package core

// Tests for gpu-scheduler written as small stories: all-or-nothing placement,
// backfill, ordering, starvation protection, holding machines and bin-packing.

import (
	"fmt"
	"strings"
	"testing"
)

// gang builds a job of n pods with per GPUs each, created at tick created.
func gang(id string, n int, per int64, prio int32, created int64, seq *int64) (*Job, []*Task) {
	j := &Job{ID: id, Priority: prio, MinMember: n, Created: created}
	for i := range n {
		t := &Task{ID: fmt.Sprintf("%s-%d", id, i), Job: id, Priority: prio, Created: created, Seq: *seq,
			Request: Resources{GPU: per, MilliCPU: 1000, MemoryMB: 1000}}
		*seq++
		j.Tasks = append(j.Tasks, t)
	}
	return j, j.Tasks
}

// allocatedGPUs counts GPUs in use across the snapshot.
func allocatedGPUs(s *Snapshot) int64 {
	var n int64
	for _, ni := range s.Nodes {
		n += ni.Used.GPU
	}
	return n
}

func TestSchedulerPlacesWholeGangOrNothing(t *testing.T) {
	var seq int64
	big, bigTasks := gang("big", 3, 8, 0, 0, &seq) // needs 24 GPUs; the 2-node cluster has 16
	jobs := map[string]*Job{"big": big}
	snap := NewSnapshot(testNodes())

	d := NewScheduler().Schedule(snap, bigTasks, jobs)
	if len(d.Bindings) != 0 {
		t.Fatalf("bound %d pods of a gang that cannot fully fit: %v", len(d.Bindings), d.Bindings)
	}
	if allocatedGPUs(snap) != 0 {
		t.Error("Schedule modified the input snapshot")
	}
	for _, tk := range bigTasks {
		r := d.Pending[tk.ID]
		if !strings.HasPrefix(r, GangReasonPrefix) || !strings.Contains(r, "only 2 fit now") {
			t.Errorf("pending reason for %s = %q", tk.ID, r)
		}
	}
}

func TestSchedulerBackfillsPastAGangThatDoesNotFit(t *testing.T) {
	var seq int64
	big, bigTasks := gang("big", 3, 8, 0, 0, &seq)
	small, smallTasks := gang("small", 2, 4, 0, 1, &seq)
	jobs := map[string]*Job{"big": big, "small": small}

	d := NewScheduler().Schedule(NewSnapshot(testNodes()), append(bigTasks, smallTasks...), jobs)
	if len(d.Bindings) != 2 {
		t.Fatalf("bindings = %v, want both pods of small", d.Bindings)
	}
	for _, b := range d.Bindings {
		if !strings.HasPrefix(b.TaskID, "small-") {
			t.Errorf("bound %s, want only small's pods", b.TaskID)
		}
	}
}

func TestGangsOrderByPriorityThenAge(t *testing.T) {
	var seq int64
	old, oldT := gang("old", 1, 1, 0, 0, &seq)
	young, youngT := gang("young", 1, 1, 0, 5, &seq)
	vip, vipT := gang("vip", 1, 1, 10, 9, &seq)
	jobs := map[string]*Job{"old": old, "young": young, "vip": vip}

	pending := append(append(youngT, oldT...), vipT...)
	var got []string
	for _, g := range Gangs(pending, jobs) {
		got = append(got, g.Job.ID)
	}
	if want := "vip old young"; strings.Join(got, " ") != want {
		t.Errorf("order = %v, want %s", got, want)
	}
}

func TestSchedulerTreatsTasksWithoutAJobAsGangsOfOne(t *testing.T) {
	d := NewScheduler().Schedule(NewSnapshot(testNodes()), []*Task{task("solo", 2)}, nil)
	if len(d.Bindings) != 1 || d.Bindings[0].TaskID != "solo" {
		t.Errorf("bindings = %v", d.Bindings)
	}
}

// fourNodes is a 4-machine, 32-GPU cluster. Only n1 is labeled model=h100.
func fourNodes() []*Node {
	var ns []*Node
	for i := 1; i <= 4; i++ {
		model := "a100"
		if i == 1 {
			model = "h100"
		}
		ns = append(ns, &Node{Name: fmt.Sprintf("n%d", i), Labels: map[string]string{"model": model},
			Capacity: Resources{GPU: 8, MilliCPU: 64000, MemoryMB: 512000}})
	}
	return ns
}

// running places a task of `gpus` GPUs on node, created at tick created.
func running(t *testing.T, s *Snapshot, id, node string, gpus, created int64) {
	t.Helper()
	tk := task(id, gpus)
	tk.Created = created
	if err := s.Assign(tk, node); err != nil {
		t.Fatal(err)
	}
}

// protectedIn returns which of the named jobs the decision marked as protected.
func protectedIn(d Decision, jobs ...string) []string {
	var got []string
	for _, j := range jobs {
		if strings.Contains(d.Pending[j+"-0"], "Protected:") {
			got = append(got, j)
		}
	}
	return got
}

// Story: "big" (2x8) arrived at tick 0 and does not fit. It is protected only once
// jobs that arrived after it hold at least 8 GPUs, half its size.
func TestProtectionStartsWhenOvertaken(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(*testing.T, *Snapshot)
		protected bool
	}{
		{"older jobs fill the cluster", func(t *testing.T, s *Snapshot) {
			for i := 1; i <= 4; i++ {
				running(t, s, fmt.Sprintf("old%d", i), fmt.Sprintf("n%d", i), 6, -5)
			}
		}, false},
		{"newer jobs hold 6, under half of the 16 it needs", func(t *testing.T, s *Snapshot) {
			running(t, s, "new1", "n1", 6, 3)
			running(t, s, "old2", "n2", 6, -5)
			running(t, s, "old3", "n3", 6, -5)
			running(t, s, "old4", "n4", 6, -5)
		}, false},
		{"newer jobs hold 12, over half", func(t *testing.T, s *Snapshot) {
			running(t, s, "new1", "n1", 6, 3)
			running(t, s, "new2", "n2", 6, 3)
			running(t, s, "old3", "n3", 6, -5)
			running(t, s, "old4", "n4", 6, -5)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seq int64
			big, bigT := gang("big", 2, 8, 0, 0, &seq)
			snap := NewSnapshot(fourNodes())
			tc.setup(t, snap)
			d := halfSizeRule().Schedule(snap, bigT, map[string]*Job{"big": big})
			if got := len(protectedIn(d, "big")) == 1; got != tc.protected {
				t.Errorf("protected = %v, want %v (reason %q)", got, tc.protected, d.Pending["big-0"])
			}
		})
	}
}

// Story: two gangs are both overtaken, but only the first in line is protected,
// so the scheduler never holds machines for several jobs at once.
func TestOnlyOneGangIsProtectedAtATime(t *testing.T) {
	var seq int64
	first, firstT := gang("first", 2, 8, 0, 0, &seq)
	second, secondT := gang("second", 2, 8, 0, 1, &seq)
	snap := NewSnapshot(fourNodes())
	for i := 1; i <= 4; i++ {
		running(t, snap, fmt.Sprintf("new%d", i), fmt.Sprintf("n%d", i), 6, 5)
	}
	d := halfSizeRule().Schedule(snap, append(firstT, secondT...), map[string]*Job{"first": first, "second": second})
	if got := protectedIn(d, "first", "second"); strings.Join(got, ",") != "first" {
		t.Errorf("protected %v, want only first", got)
	}
}

// Story: big (2x8) is overtaken by newer jobs on n1 and n2. n3 runs an old 2-GPU
// job and n4 is empty, so those two are held for big: small (1x4) would fit on
// either but must wait.
func TestProtectedGangHoldsMachines(t *testing.T) {
	var seq int64
	big, bigT := gang("big", 2, 8, 0, 0, &seq)
	small, smallT := gang("small", 1, 4, 0, 6, &seq)
	snap := NewSnapshot(fourNodes())
	running(t, snap, "new1", "n1", 8, 5)
	running(t, snap, "new2", "n2", 8, 5)
	running(t, snap, "old3", "n3", 2, -5)

	d := halfSizeRule().Schedule(snap, append(bigT, smallT...), map[string]*Job{"big": big, "small": small})
	if len(d.Bindings) != 0 {
		t.Errorf("bound %v; want nothing started on machines held for big", d.Bindings)
	}
	if r := d.Pending["big-0"]; !strings.Contains(r, "Holding n3, n4 for it.") {
		t.Errorf("big's reason = %q", r)
	}
	if r := d.Pending["small-0"]; !strings.Contains(r, "n3, n4 held for big.") {
		t.Errorf("small's reason = %q", r)
	}
}

// Story: as above, but n2's job is older than big and n1's newer job is small, so
// big has not been overtaken by enough (6 of the 8 it takes). Nothing is held and
// small backfills, packed onto the partly used n3 so that n4 stays whole.
func TestGangNotOvertakenDoesNotHold(t *testing.T) {
	var seq int64
	big, bigT := gang("big", 2, 8, 0, 0, &seq)
	small, smallT := gang("small", 1, 4, 0, 6, &seq)
	snap := NewSnapshot(fourNodes())
	running(t, snap, "new1", "n1", 6, 5)
	running(t, snap, "old2", "n2", 8, -5)
	running(t, snap, "old3", "n3", 2, -5)

	d := halfSizeRule().Schedule(snap, append(bigT, smallT...), map[string]*Job{"big": big, "small": small})
	if len(d.Bindings) != 1 || d.Bindings[0] != (Binding{TaskID: "small-0", Node: "n3"}) {
		t.Errorf("bindings = %v; want small to backfill onto n3", d.Bindings)
	}
}

// Story: huge (3x8) only runs on model=h100 machines, and there is just one. It is
// overtaken, but holding machines would waste them forever, so nothing is held.
func TestGangThatCanNeverFitHoldsNothing(t *testing.T) {
	var seq int64
	huge, hugeT := gang("huge", 3, 8, 0, 0, &seq)
	for _, tk := range hugeT {
		tk.NodeSelector = map[string]string{"model": "h100"}
	}
	small, smallT := gang("small", 1, 4, 0, 6, &seq)
	snap := NewSnapshot(fourNodes())
	running(t, snap, "new1", "n1", 8, 5)
	running(t, snap, "new2", "n2", 8, 5)
	running(t, snap, "new3", "n3", 8, 5)

	d := halfSizeRule().Schedule(snap, append(hugeT, smallT...), map[string]*Job{"huge": huge, "small": small})
	if r := d.Pending["huge-0"]; !strings.Contains(r, "Protected:") || strings.Contains(r, "Holding") {
		t.Errorf("huge's reason = %q; want protected but nothing held", r)
	}
	if len(d.Bindings) != 1 || d.Bindings[0].TaskID != "small-0" {
		t.Errorf("bindings = %v; want small to run", d.Bindings)
	}
}

// Story: big (1x8) is overtaken and needs one machine. n4 is the emptiest, so only
// n4 is held; small (1x2) still runs on n3.
func TestHoldTakesOnlyAsManyMachinesAsNeeded(t *testing.T) {
	var seq int64
	big, bigT := gang("big", 1, 8, 0, 0, &seq)
	small, smallT := gang("small", 1, 2, 0, 6, &seq)
	snap := NewSnapshot(fourNodes())
	running(t, snap, "new1", "n1", 8, 5)
	running(t, snap, "new2", "n2", 8, 5)
	running(t, snap, "old3", "n3", 5, -5)
	running(t, snap, "old4", "n4", 1, -5)

	d := halfSizeRule().Schedule(snap, append(bigT, smallT...), map[string]*Job{"big": big, "small": small})
	if len(d.Bindings) != 1 || d.Bindings[0] != (Binding{TaskID: "small-0", Node: "n3"}) {
		t.Errorf("bindings = %v; want small on n3, n4 held for big", d.Bindings)
	}
}

// Story: every machine has 1 free GPU, so big (2x8) cannot fit. Each cycle a new
// 4x1 gang arrives and fits in the gaps, then (in this test) finishes before the
// next cycle, so newer jobs never pile up. Only the running tally notices: after
// 4 cycles big has been skipped by 16 GPUs, its own size, and is protected.
func TestTallyCatchesASlowTrickle(t *testing.T) {
	sc := &Scheduler{Trigger: TriggerSkippedTally}
	var seq int64
	big, bigT := gang("big", 2, 8, 0, 0, &seq)
	for cycle := 1; cycle <= 5; cycle++ {
		snap := NewSnapshot(fourNodes())
		snap.Now = int64(cycle)
		for i := 1; i <= 4; i++ {
			running(t, snap, fmt.Sprintf("old%d", i), fmt.Sprintf("n%d", i), 7, -5)
		}
		id := fmt.Sprintf("trickle%d", cycle)
		tr, trT := gang(id, 4, 1, 0, int64(cycle), &seq)
		d := sc.Schedule(snap, append(bigT, trT...), map[string]*Job{"big": big, id: tr})

		wantProtected := cycle == 5 // tallies from cycles 1-4 add up to 16
		if got := len(protectedIn(d, "big")) == 1; got != wantProtected {
			t.Errorf("cycle %d: protected = %v, want %v (reason %q)", cycle, got, wantProtected, d.Pending["big-0"])
		}
		if !wantProtected && len(d.Bindings) != 4 {
			t.Errorf("cycle %d: bindings = %v, want the trickle gang placed", cycle, d.Bindings)
		}
	}
	// The default trigger never fires here: newer jobs hold 0 GPUs at every moment.
	snap := NewSnapshot(fourNodes())
	for i := 1; i <= 4; i++ {
		running(t, snap, fmt.Sprintf("old%d", i), fmt.Sprintf("n%d", i), 7, -5)
	}
	if d := halfSizeRule().Schedule(snap, bigT, map[string]*Job{"big": big}); len(protectedIn(d, "big")) != 0 {
		t.Errorf("default trigger protected big: %q", d.Pending["big-0"])
	}
}

func TestTallyIsForgottenOnceTheJobStarts(t *testing.T) {
	sc := &Scheduler{Trigger: TriggerSkippedTally, skipped: map[string]int64{"gone": 99, "big": 3}}
	var seq int64
	big, bigT := gang("big", 2, 8, 0, 0, &seq)
	sc.Schedule(NewSnapshot(fourNodes()), bigT, map[string]*Job{"big": big}) // big fits and starts
	if len(sc.skipped) != 0 {
		t.Errorf("skipped = %v, want empty once no job is waiting", sc.skipped)
	}
}

// halfSizeRule is the scheduler with the snapshot-only trigger, for tests of that rule.
func halfSizeRule() *Scheduler { return &Scheduler{Trigger: TriggerNewerRunning} }
