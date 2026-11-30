package core

// Tests for topology: multi-machine gangs go inside one rack when possible.

import (
	"fmt"
	"strings"
	"testing"
)

// rackedNodes is a 4-machine, 32-GPU cluster in two racks: r1 = n1, n2 and r2 = n3, n4.
func rackedNodes() []*Node {
	var ns []*Node
	for i := 1; i <= 4; i++ {
		rack := "r1"
		if i > 2 {
			rack = "r2"
		}
		ns = append(ns, &Node{Name: fmt.Sprintf("n%d", i), Rack: rack,
			Capacity: Resources{GPU: 8, MilliCPU: 64000, MemoryMB: 512000}})
	}
	return ns
}

// racksOf returns the racks a decision put the given job's pods in.
func racksOf(s *Snapshot, d Decision, job string) map[string]bool {
	out := map[string]bool{}
	for _, b := range d.Bindings {
		if len(b.TaskID) > len(job) && b.TaskID[:len(job)+1] == job+"-" {
			out[s.Node(b.Node).Node.Rack] = true
		}
	}
	return out
}

// Story: n1 (r1) and n3 (r2) each run a 2-GPU job. A 2x6 gang arrives. Packing alone
// picks the fullest machines that fit, n1 then n3, which splits it across racks.
// Topology keeps it in one rack: n1 and n2.
func TestTopologyKeepsGangInOneRack(t *testing.T) {
	var seq int64
	g, gT := gang("train", 2, 6, 0, 0, &seq)
	for _, tc := range []struct {
		name      string
		sc        *Scheduler
		wantRacks int
	}{
		{"packing only", &Scheduler{IgnoreRacks: true}, 2},
		{"with topology", NewScheduler(), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := NewSnapshot(rackedNodes())
			running(t, snap, "a", "n1", 2, -5)
			running(t, snap, "b", "n3", 2, -5)
			d := tc.sc.Schedule(snap, gT, map[string]*Job{"train": g})
			if len(d.Bindings) != 2 {
				t.Fatalf("bindings = %v, want both pods placed", d.Bindings)
			}
			if got := len(racksOf(snap, d, "train")); got != tc.wantRacks {
				t.Errorf("gang spans %d racks (%v), want %d", got, d.Bindings, tc.wantRacks)
			}
		})
	}
}

// Story: r1 has 10 GPUs free and r2 has 16. A 2x4 gang fits in either; it goes to
// r1, the fuller rack, so r2 stays whole for a bigger gang.
func TestTopologyPrefersTheFullerRack(t *testing.T) {
	var seq int64
	g, gT := gang("train", 2, 4, 0, 0, &seq)
	snap := NewSnapshot(rackedNodes())
	running(t, snap, "a", "n1", 6, -5)
	d := NewScheduler().Schedule(snap, gT, map[string]*Job{"train": g})
	if r := racksOf(snap, d, "train"); len(r) != 1 || !r["r1"] {
		t.Errorf("gang placed in racks %v (%v), want only r1", r, d.Bindings)
	}
}

// Story: every machine has exactly 4 GPUs free, so no rack can hold a 3x4 gang right
// now (a rack has two machines, room for two pods). With StartSplitRightAway the
// gang starts across both racks instead of waiting for one.
func TestTopologyFallsBackToSplitting(t *testing.T) {
	var seq int64
	g, gT := gang("train", 3, 4, 0, 0, &seq)
	snap := NewSnapshot(rackedNodes())
	for i := 1; i <= 4; i++ {
		running(t, snap, fmt.Sprintf("busy%d", i), fmt.Sprintf("n%d", i), 4, -5)
	}
	d := (&Scheduler{StartSplitRightAway: true}).Schedule(snap, gT, map[string]*Job{"train": g})
	if len(d.Bindings) != 3 || len(racksOf(snap, d, "train")) != 2 {
		t.Errorf("bindings = %v; want all 3 pods placed across both racks", d.Bindings)
	}
}

// Story: each rack has one empty machine and one with a 2-GPU job, so a 2x8 gang
// cannot fit inside either rack but could start right now across both (n2 + n4).
// With StartSplitRightAway it starts split. By default it waits for one rack until
// it has been overtaken; then it starts split after all.
func TestWaitForRack(t *testing.T) {
	setup := func(t *testing.T) *Snapshot {
		snap := NewSnapshot(rackedNodes())
		running(t, snap, "a", "n1", 2, -5)
		running(t, snap, "b", "n3", 2, -5)
		return snap
	}
	var seq int64
	g, gT := gang("train", 2, 8, 0, 0, &seq)
	jobs := map[string]*Job{"train": g}

	if d := (&Scheduler{StartSplitRightAway: true}).Schedule(setup(t), gT, jobs); len(d.Bindings) != 2 {
		t.Errorf("start split right away: bindings = %v, want it to start across racks", d.Bindings)
	}
	d := NewScheduler().Schedule(setup(t), gT, jobs)
	if len(d.Bindings) != 0 || !strings.Contains(d.Pending["train-0"], "waits for room in one rack") {
		t.Errorf("wait for rack: bindings %v, reason %q; want it waiting", d.Bindings, d.Pending["train-0"])
	}
	overtaken := &Scheduler{skipped: map[string]int64{"train": 16}}
	if d := overtaken.Schedule(setup(t), gT, jobs); len(d.Bindings) != 2 {
		t.Errorf("overtaken: bindings = %v, want it to stop waiting and start across racks", d.Bindings)
	}
}

// Story: big (2x8) is protected (a newer job holds n2). The two emptiest machines
// are n3 (7 free, r2) and n1 (6 free, r1), so HoldAnywhere picks one in each rack.
// By default r2's two machines, n3 and n4, are held, so big starts inside one rack.
func TestHoldInOneRack(t *testing.T) {
	setup := func(t *testing.T) *Snapshot {
		snap := NewSnapshot(rackedNodes())
		running(t, snap, "old1", "n1", 2, -5)
		running(t, snap, "new2", "n2", 8, 5)
		running(t, snap, "old3", "n3", 1, -5)
		running(t, snap, "old4", "n4", 3, -5)
		return snap
	}
	var seq int64
	g, gT := gang("big", 2, 8, 0, 0, &seq)
	jobs := map[string]*Job{"big": g}
	for _, tc := range []struct {
		name string
		sc   *Scheduler
		want string
	}{
		{"anywhere", &Scheduler{Trigger: TriggerNewerRunning, HoldAnywhere: true}, "Holding n1, n3 for it."},
		{"one rack", &Scheduler{Trigger: TriggerNewerRunning}, "Holding n3, n4 for it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.sc.Schedule(setup(t), gT, jobs)
			if r := d.Pending["big-0"]; !strings.Contains(r, tc.want) {
				t.Errorf("reason = %q, want %q", r, tc.want)
			}
		})
	}
}

// Story: a 3x8 gang needs 24 GPUs but a rack has only 16, so no rack can ever hold
// it. Waiting for a rack must not apply to it (it would wait forever once no
// newer jobs arrive to overtake it); it starts across racks right away.
func TestWaitForRackSkipsGangsBiggerThanARack(t *testing.T) {
	var seq int64
	g, gT := gang("huge", 3, 8, 0, 0, &seq)
	d := NewScheduler().Schedule(NewSnapshot(rackedNodes()), gT, map[string]*Job{"huge": g})
	if len(d.Bindings) != 3 {
		t.Errorf("bindings = %v, want all 3 pods placed across racks", d.Bindings)
	}
}

// The decision reports held machines as data, not only in the reason text, so the
// simulator and dashboard can show them.
func TestDecisionReportsHeldMachines(t *testing.T) {
	snap := NewSnapshot(rackedNodes())
	running(t, snap, "old1", "n1", 2, -5)
	running(t, snap, "new2", "n2", 8, 5)
	running(t, snap, "old3", "n3", 1, -5)
	running(t, snap, "old4", "n4", 3, -5)
	var seq int64
	g, gT := gang("big", 2, 8, 0, 0, &seq)
	d := (&Scheduler{Trigger: TriggerNewerRunning}).Schedule(snap, gT, map[string]*Job{"big": g})
	if len(d.Held) != 2 || d.Held["n3"] != "big" || d.Held["n4"] != "big" {
		t.Errorf("held = %v, want n3 and n4 held for big", d.Held)
	}
	if d := NewScheduler().Schedule(NewSnapshot(rackedNodes()), gT, map[string]*Job{"big": g}); d.Held != nil {
		t.Errorf("held = %v, want nothing held when big fits", d.Held)
	}
}
