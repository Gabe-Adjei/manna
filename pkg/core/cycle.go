package core

// gpu-scheduler's scheduling cycle: order the waiting gangs, place each one whole,
// protect a gang that keeps being overtaken, and choose machines by bin-packing.

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Scheduler is gpu-scheduler's policy. Features land one at a time (docs/PLAN.md, Phase 4):
//
//   - Gang scheduling (done): a job's pods are placed all together or not at all,
//     so no GPU is ever held by a job that cannot run. A gang that does not fit
//     does not block smaller gangs behind it from fitting into the gaps (backfill).
//   - GPU bin-packing (done): each pod goes on the machine with the fewest free
//     GPUs that still fits it. Small jobs share partly used machines, which keeps
//     whole machines free for the 8-GPU pods of big jobs (see NodeChoice).
//   - Starvation protection (done): backfill can starve big gangs, because small
//     ones keep taking the gaps before a big one ever fits. A gang that does not
//     fit becomes protected, one at a time, once it has been overtaken by newer
//     jobs (see Trigger). Both triggers are relative to the gang's own size, so
//     they adapt to load by themselves: there is no wait limit for an operator to tune.
//     The scheduler holds machines for it: no new gang starts on them, running
//     work finishes normally, and the freed GPUs collect until the protected gang
//     fits. No run-time estimates are needed, which real clusters rarely have.
//   - Not yet: topology, fair share, gang-aware preemption.
type Scheduler struct {
	Trigger    Trigger
	NodeChoice NodeChoice
	// skipped is, per waiting job, the GPUs of newer gangs that started while it
	// waited. Only TriggerSkippedTally uses it.
	skipped map[string]int64
}

// NodeChoice decides which machine a pod goes on, among those where it fits.
type NodeChoice int

const (
	// Pack (the default) picks the machine with the fewest free GPUs left after
	// placing the pod: fill partly used machines first, keep empty ones empty.
	Pack NodeChoice = iota
	// Spread picks the machine with the most free GPUs, like the default
	// kube-scheduler's LeastAllocated scoring. Kept to measure what packing adds.
	Spread
)

// picker returns the function that implements this node choice.
func (c NodeChoice) picker() NodePicker {
	if c == Spread {
		return pickSpread
	}
	return pickPack
}

// Trigger decides when a waiting gang has been overtaken enough to be protected.
type Trigger int

const (
	// TriggerSkippedTally (the default) keeps a running tally: every time a newer
	// gang starts while this one waits, its GPUs are added. Protect once the tally
	// reaches the gang's full size. It catches a slow trickle of short jobs that
	// finish before they ever pile up, and benchmarked best at 85% and 95% load
	// (docs/PLAN.md, section 4.5). The tally lives in memory, so a real cluster must
	// persist it on the job to survive a scheduler restart (Phase 5).
	TriggerSkippedTally Trigger = iota
	// TriggerNewerRunning looks only at the cluster right now: protect once jobs
	// that arrived later hold at least half the GPUs the gang needs. Needs no
	// memory, since a restarted scheduler recomputes it from pod creation times.
	// (Requiring its full size almost never fired for whole-cluster gangs.)
	TriggerNewerRunning
)

// NewScheduler returns gpu-scheduler's policy.
func NewScheduler() *Scheduler { return &Scheduler{} }

// Name implements Policy.
func (*Scheduler) Name() string { return "gpu-scheduler" }

// Schedule implements Policy.
func (sc *Scheduler) Schedule(snap *Snapshot, pending []*Task, jobs map[string]*Job) Decision {
	s := snap.Clone()
	d := Decision{Pending: map[string]string{}}
	gangs := Gangs(pending, jobs)
	sc.forgetStarted(gangs)
	var protected *Gang
	var held map[string]bool // machines no gang after the protected one may use
	var started, waiting []*Gang
	for _, g := range gangs {
		pick := sc.NodeChoice.picker()
		if held != nil {
			pick = avoiding(held, pick)
		}
		bindings, fitted, ok := PlaceGang(s, g, pick)
		if ok {
			d.Bindings = append(d.Bindings, bindings...)
			started = append(started, g)
			continue
		}
		waiting = append(waiting, g)
		reason := GangReason(s, g, fitted)
		if why, yes := sc.overtaken(s, g); protected == nil && yes {
			protected = g
			held = holdFor(s, g)
			reason += fmt.Sprintf(" Protected: %s.", why)
			if held != nil {
				reason += fmt.Sprintf(" Holding %s for it.", strings.Join(sortedKeys(held), ", "))
			}
		} else if held != nil {
			reason += fmt.Sprintf(" %s held for %s.", strings.Join(sortedKeys(held), ", "), protected.Job.ID)
		}
		for _, t := range g.Tasks {
			d.Pending[t.ID] = reason
		}
	}
	sc.tally(started, waiting)
	return d
}

// overtaken applies the trigger to a gang that did not fit, and says why in words.
func (sc *Scheduler) overtaken(s *Snapshot, g *Gang) (string, bool) {
	if sc.Trigger == TriggerSkippedTally {
		n := sc.skipped[g.Job.ID]
		return fmt.Sprintf("newer jobs have started on %d GPUs while it waited", n), n >= g.GPUs()
	}
	n := gpusHeldByNewerJobs(s, g)
	return fmt.Sprintf("jobs that arrived later hold %d GPUs", n), 2*n >= g.GPUs()
}

// tally adds the GPUs of every gang that started this cycle to each older gang
// still waiting: it was skipped by that much.
func (sc *Scheduler) tally(started, waiting []*Gang) {
	if sc.Trigger != TriggerSkippedTally {
		return
	}
	if sc.skipped == nil {
		sc.skipped = map[string]int64{}
	}
	for _, st := range started {
		delete(sc.skipped, st.Job.ID) // it is no longer waiting
	}
	for _, w := range waiting {
		for _, st := range started {
			if st.Job.Created > w.Job.Created {
				sc.skipped[w.Job.ID] += st.GPUs()
			}
		}
	}
}

// forgetStarted drops tallies of jobs that are no longer waiting.
func (sc *Scheduler) forgetStarted(gangs []*Gang) {
	if len(sc.skipped) == 0 {
		return
	}
	still := make(map[string]bool, len(gangs))
	for _, g := range gangs {
		still[g.Job.ID] = true
	}
	for id := range sc.skipped {
		if !still[id] {
			delete(sc.skipped, id)
		}
	}
}

// pickPack chooses the feasible node with the fewest free GPUs, first in node order
// on ties. GPUs are the scarce resource, so they decide; CPU and memory only have
// to fit.
func pickPack(s *Snapshot, t *Task) *NodeInfo {
	var best *NodeInfo
	for _, n := range s.Nodes {
		if ok, _ := CheckFit(n, t); ok && (best == nil || n.Free().GPU < best.Free().GPU) {
			best = n
		}
	}
	return best
}

// pickSpread chooses the feasible node with the most free GPUs, first in node order
// on ties. GPUs are the scarce resource, so this mirrors the default scheduler's
// LeastAllocated spreading, minus its random tie-break.
func pickSpread(s *Snapshot, t *Task) *NodeInfo {
	var best *NodeInfo
	for _, n := range s.Nodes {
		if ok, _ := CheckFit(n, t); ok && (best == nil || n.Free().GPU > best.Free().GPU) {
			best = n
		}
	}
	return best
}

// gpusHeldByNewerJobs counts GPUs held right now by running tasks of jobs created
// after g's. Real clusters have this from pod creation timestamps.
func gpusHeldByNewerJobs(s *Snapshot, g *Gang) int64 {
	var n int64
	for _, ni := range s.Nodes {
		for _, t := range ni.Tasks() {
			if t.Created > g.Job.Created {
				n += t.Request.GPU
			}
		}
	}
	return n
}

// holdFor picks the machines a protected gang will start on: the emptiest first,
// until their full capacity covers every task. Running work on them is left alone;
// it is counted as if already gone, because it will finish and nothing new starts.
// Returns nil if the gang could not fit even on an empty cluster, since holding
// machines for it would waste them forever. Assumes the gang's tasks are identical,
// as the pods of one job are.
func holdFor(s *Snapshot, g *Gang) map[string]bool {
	t := g.Tasks[0]
	nodes := slices.Clone(s.Nodes)
	slices.SortStableFunc(nodes, func(a, b *NodeInfo) int { return cmp.Compare(b.Free().GPU, a.Free().GPU) })
	held := map[string]bool{}
	need := len(g.Tasks)
	for _, n := range nodes {
		if ok, _ := MatchesNode(n, t); !ok {
			continue
		}
		room := n.Node.Capacity
		fits := 0
		for fits < need && t.Request.LessEqual(room) {
			room = room.Sub(t.Request)
			fits++
		}
		if fits == 0 {
			continue
		}
		held[n.Node.Name] = true
		if need -= fits; need == 0 {
			return held
		}
	}
	return nil
}

// avoiding wraps pick so it never chooses a held machine.
func avoiding(held map[string]bool, pick NodePicker) NodePicker {
	return func(s *Snapshot, t *Task) *NodeInfo {
		// Hide held machines by asking pick about a view without them.
		view := *s
		view.Nodes = slices.DeleteFunc(slices.Clone(s.Nodes), func(n *NodeInfo) bool { return held[n.Node.Name] })
		return pick(&view, t)
	}
}

// sortedKeys returns the keys of m in alphabetical order, for stable messages.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
