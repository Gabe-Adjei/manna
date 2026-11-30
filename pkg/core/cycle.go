package core

// gpu-scheduler's scheduling cycle: order the waiting gangs, place each one whole,
// protect a gang that keeps being overtaken, and choose machines by bin-packing.

import (
	"cmp"
	"fmt"
	"maps"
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
//   - Topology (done): a gang that needs several machines is placed inside one
//     rack when any rack has room, because its pods exchange data every training
//     step and links inside a rack are faster. Among racks with room, the one with
//     the fewest free GPUs is chosen, keeping emptier racks for bigger gangs. If
//     no rack has room right now, a gang that fits in one rack waits for one until
//     it has been overtaken, then starts across racks. Machines held for a
//     protected gang come from one rack too when it fits.
//   - Fair share between teams (done): every active team deserves an equal slice
//     of the cluster unless FixedShares says otherwise (see TeamShares). Waiting
//     gangs are tried team by team, always from the team owed the most GPUs, so
//     one team flooding the queue cannot lock the others out. Within a team the
//     order stays priority, then age. Taking borrowed GPUs back right away needs
//     preemption; until then they return to the owed team as they free up.
//   - Gang-aware preemption (done): a gang that still cannot start may evict
//     lower-priority jobs, always whole jobs, chosen by ChooseVictims. Reclaim: a
//     gang of a team owed GPUs may also evict jobs, of equal or lower priority, of
//     teams borrowing beyond their share, never pushing them below it. The gang is
//     nominated and tried first next cycle, once the victims have gone.
type Scheduler struct {
	Trigger    Trigger
	NodeChoice NodeChoice
	// IgnoreRacks turns topology off, so gangs are placed with no regard to racks.
	// Kept to measure what topology adds.
	IgnoreRacks bool
	// StartSplitRightAway turns off waiting for a rack. By default a multi-machine
	// gang that some rack could hold waits for room in one rack instead of starting
	// across racks, until it has been overtaken (the same test that makes a gang
	// protected). Kept to measure what waiting adds; see docs/PLAN.md 4.7.
	StartSplitRightAway bool
	// HoldAnywhere turns off holding in one rack. By default a protected gang's
	// held machines come from a single rack when one rack can fit it, so it starts
	// together. Kept to measure what that adds.
	HoldAnywhere bool
	// FixedShares optionally sets how many GPUs a team deserves. Teams not listed
	// split the rest equally, so with nothing set every active team gets the same.
	FixedShares map[string]int64
	// IgnoreTeams turns fair share off: gangs are tried in priority-then-age order
	// whatever team they belong to. Kept to measure what fair share adds.
	IgnoreTeams bool
	// NoPreemption turns preemption off: a waiting gang never evicts running jobs.
	NoPreemption bool
	// NoReclaim turns reclaim off: a team owed GPUs gets them back only as the
	// borrowing team's jobs finish, never by evicting them.
	NoReclaim bool
	// VictimOrder decides what matters most when choosing victims (see VictimOrder).
	VictimOrder VictimOrder
	// nominated holds the job IDs that preempted last cycle; they are tried first
	// this cycle, before any other gang, so nobody else takes the freed GPUs.
	nominated map[string]bool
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
	// Each team's share as the cycle starts, before anything is placed: fair share
	// orders by it, and the tally uses it to tell fair overtakes from unfair ones.
	var shares map[string]TeamShare
	if !sc.IgnoreTeams {
		shares = TeamShares(s, gangs, sc.FixedShares)
	}

	// Decide protection before placing anything, so the hold is in force for every
	// gang this cycle. (Deciding it on reaching the protected gang let gangs tried
	// earlier, which fair share often puts first, take the machines being emptied.)
	protected, held := sc.protect(s, gangs)
	nominated := sc.nominated
	sc.nominated = nil

	var started, waiting []*Gang
	next := sc.nominatedFirst(gangs, nominated, func(rest []*Gang) func([]*Gang) *Gang {
		return sc.order(s, rest, shares)
	})
	for g := next(nil); g != nil; g = next(started) {
		// The protected gang and nominated gangs may use held machines.
		bindings, fitted, ok, waitRack, pick := sc.try(s, g, held, g == protected || nominated[g.Job.ID])
		if ok {
			d.Bindings = append(d.Bindings, bindings...)
			started = append(started, g)
			continue
		}
		waiting = append(waiting, g)
		reason := GangReason(s, g, fitted)
		if waitRack {
			if _, _, could := PlaceGang(s.Clone(), g, pick); could {
				reason += " It could start now across racks, but waits for room in one rack."
			}
		}
		if g == protected {
			why, _ := sc.overtaken(s, g)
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
	if held != nil {
		d.Held = make(map[string]string, len(held))
		for n := range held {
			d.Held[n] = protected.Job.ID
		}
	}
	if !sc.NoPreemption {
		sc.preempt(s, &d, waiting, started)
	}
	sc.tally(started, waiting, shares)
	return d
}

// nominatedFirst hands out the gangs nominated last cycle first, in the usual
// order, then every other gang in the order rest builds.
func (sc *Scheduler) nominatedFirst(gangs []*Gang, nominated map[string]bool,
	rest func([]*Gang) func([]*Gang) *Gang) func([]*Gang) *Gang {
	var first, others []*Gang
	for _, g := range gangs {
		if nominated[g.Job.ID] {
			first = append(first, g)
		} else {
			others = append(others, g)
		}
	}
	next := rest(others)
	return func(started []*Gang) *Gang {
		if len(first) > 0 {
			g := first[0]
			first = first[1:]
			return g
		}
		return next(started)
	}
}

// preempt lets gangs that are still waiting evict lower-priority jobs. Gangs go
// highest priority first. For each, the candidates are running jobs of strictly
// lower priority that did not start this cycle and are not already being evicted;
// ChooseVictims picks the cheapest whole jobs whose removal lets it fit. The
// victims' pods are added to the evictions, the gang's space is reserved in s so
// later preemptors this cycle do not count on it, and the gang is nominated to go
// first next cycle, when the victims have gone.
func (sc *Scheduler) preempt(s *Snapshot, d *Decision, waiting, started []*Gang) {
	startedJobs := map[string]bool{}
	for _, g := range started {
		startedJobs[g.Job.ID] = true
	}
	evicted := map[string]bool{}
	reclaim := !sc.NoReclaim && !sc.IgnoreTeams
	order := slices.Clone(waiting)
	slices.SortStableFunc(order, func(a, b *Gang) int {
		return cmp.Or(cmp.Compare(b.Job.Priority, a.Job.Priority), cmp.Compare(a.Job.Created, b.Job.Created))
	})
	for _, g := range order {
		// Shares as they stand now, after this cycle's placements and evictions so far.
		var shares map[string]TeamShare
		mayReclaim := false
		if reclaim {
			shares = TeamShares(s, waiting, sc.FixedShares)
			mayReclaim = g.GPUs() <= shares[g.Job.Queue].Owed()
		}
		// Pods already shutting down will free their GPUs soon: plan as if they were
		// gone, and never pick them as victims again.
		soon := withoutLeaving(s)
		fits := func(t *Snapshot) (int, bool) {
			_, fitted, ok, _, _ := sc.try(t.Clone(), g, nil, true)
			return fitted, ok
		}
		if _, ok := fits(soon); ok {
			if hasLeaving(s) {
				sc.nominate(g)
				for _, t := range g.Tasks {
					d.Pending[t.ID] += " Waiting for evicted pods to finish shutting down; it starts once they have."
				}
			}
			continue
		}
		var candidates []*RunningJob
		for _, j := range RunningJobs(soon) {
			if startedJobs[j.ID] || evicted[j.ID] {
				continue
			}
			lower := j.Priority < g.Job.Priority
			borrowed := mayReclaim && j.Queue != g.Job.Queue && j.Priority <= g.Job.Priority &&
				shares[j.Queue].Owed() < 0
			if lower || borrowed {
				candidates = append(candidates, j)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		victims, ok := ChooseVictims(soon, candidates, fits, sc.VictimOrder)
		if !ok || len(victims) == 0 {
			continue
		}
		if mayReclaim && !keepsShares(victims, g, shares) {
			continue // reclaiming would push a borrowing team below its own share
		}
		var names []string
		reclaimed := map[string]bool{} // teams whose borrowed GPUs are taken back
		for _, v := range victims {
			evicted[v.ID] = true
			names = append(names, v.ID)

			if v.Priority >= g.Job.Priority {
				reclaimed[v.Queue] = true
			}
			for _, t := range v.Tasks {
				d.Evictions = append(d.Evictions, t.ID)
				_ = s.Remove(t.ID)
			}
		}
		sc.try(s, g, nil, true) // reserve its space for the rest of this cycle
		sc.nominate(g)
		slices.Sort(names)
		why := "Preempting lower-priority"
		if len(reclaimed) > 0 {
			why = fmt.Sprintf("Reclaiming GPUs borrowed by %s: evicting", strings.Join(sortedKeys(reclaimed), ", "))
		}
		for _, t := range g.Tasks {
			d.Pending[t.ID] += fmt.Sprintf(" %s %s; it starts next step, once they have left.", why, strings.Join(names, ", "))
		}
	}
}

// nominate marks g to be tried first next cycle.
func (sc *Scheduler) nominate(g *Gang) {
	if sc.nominated == nil {
		sc.nominated = map[string]bool{}
	}
	sc.nominated[g.Job.ID] = true
}

// withoutLeaving returns s, or a copy of s without the pods that are shutting down.
func withoutLeaving(s *Snapshot) *Snapshot {
	if !hasLeaving(s) {
		return s
	}
	c := s.Clone()
	for _, n := range s.Nodes {
		for _, t := range n.Tasks() {
			if t.Leaving {
				_ = c.Remove(t.ID)
			}
		}
	}
	return c
}

// hasLeaving reports whether any pod in s is shutting down.
func hasLeaving(s *Snapshot) bool {
	for _, n := range s.Nodes {
		for _, t := range n.Tasks() {
			if t.Leaving {
				return true
			}
		}
	}
	return false
}

// keepsShares reports whether evicting victims leaves every team at or above its
// share, counting only victims evicted by reclaim (equal or higher priority than
// g's jobs would not be candidates otherwise; lower-priority victims may be
// evicted by priority preemption regardless of shares).
func keepsShares(victims []*RunningJob, g *Gang, shares map[string]TeamShare) bool {
	lost := map[string]int64{}
	for _, v := range victims {
		if v.Priority >= g.Job.Priority {
			lost[v.Queue] += v.GPUs()
		}
	}
	for team, gpus := range lost {
		if sh := shares[team]; sh.Used-gpus < sh.Deserved {
			return false
		}
	}
	return true
}

// protect picks this cycle's protected gang, if any: the first gang in the usual
// order (priority, then age) that has been overtaken and cannot start right now.
// It returns that gang and the machines to hold for it (nil if none can be held).
func (sc *Scheduler) protect(s *Snapshot, gangs []*Gang) (*Gang, map[string]bool) {
	for _, g := range gangs {
		if _, yes := sc.overtaken(s, g); !yes {
			continue
		}
		if _, _, fits, _, _ := sc.try(s.Clone(), g, nil, false); fits {
			continue // it will simply start this cycle
		}
		var held map[string]bool
		if !sc.HoldAnywhere && !sc.IgnoreRacks {
			held = holdInOneRack(s, g)
		}
		if held == nil {
			held = holdFor(s, g)
		}
		return g, held
	}
	return nil, nil
}

// try attempts to place g on s with the scheduler's placement rules: bin-packing,
// one rack when possible, waiting for a rack, and keeping off held machines unless
// g is the gang they are held for. It reports whether g waited for a rack, and
// the node picker used, for the pending message.
func (sc *Scheduler) try(s *Snapshot, g *Gang, held map[string]bool, isProtected bool) (
	bindings []Binding, fitted int, ok, waitRack bool, pick NodePicker) {
	pick = sc.NodeChoice.picker()
	if held != nil && !isProtected {
		pick = avoiding(held, pick)
	}
	place := PlaceGang
	if !sc.IgnoreRacks {
		place = PlaceGangInOneRack
	}
	// Waiting for one rack applies only to gangs that some rack could hold at all
	// (a gang bigger than any rack would wait forever), and only until the gang
	// has been overtaken; after that it may start across racks like any other.
	waitRack = !sc.IgnoreRacks && !sc.StartSplitRightAway && len(g.Tasks) > 1 && holdInOneRack(s, g) != nil
	if waitRack {
		if _, overtaken := sc.overtaken(s, g); overtaken {
			waitRack = false
		}
	}
	if waitRack {
		place = placeInOneRackOnly
	}
	bindings, fitted, ok = place(s, g, pick)
	return bindings, fitted, ok, waitRack, pick
}

// order returns a function that hands out the gangs to try, one at a time. Called
// with the gangs started so far, it returns the next gang, or nil when all have
// been tried. With fair share on, the next gang comes from the team owed the most
// GPUs (ties go to whichever team's next gang is earlier in the usual order), and
// a team's usage goes up as its gangs start, so GPUs are handed out in turn.
func (sc *Scheduler) order(s *Snapshot, gangs []*Gang, start map[string]TeamShare) func(started []*Gang) *Gang {
	if sc.IgnoreTeams {
		i := 0
		return func([]*Gang) *Gang {
			if i == len(gangs) {
				return nil
			}
			i++
			return gangs[i-1]
		}
	}
	shares := maps.Clone(start)             // updated as gangs start; start stays as it was
	rank := make(map[*Gang]int, len(gangs)) // position in the usual order, for ties
	queues := map[string][]*Gang{}
	for i, g := range gangs {
		rank[g] = i
		queues[g.Job.Queue] = append(queues[g.Job.Queue], g)
	}
	counted := 0 // how many of started have been added to their team's usage
	return func(started []*Gang) *Gang {
		for ; counted < len(started); counted++ {
			g := started[counted]
			sh := shares[g.Job.Queue]
			sh.Used += g.GPUs()
			shares[g.Job.Queue] = sh
		}
		// Team names can be empty (pods with no team), so track "found" separately.
		var best string
		found := false
		for team, q := range queues {
			if len(q) == 0 {
				continue
			}
			if !found {
				best, found = team, true
				continue
			}
			ob, ot := shares[best].Owed(), shares[team].Owed()
			if ot > ob || (ot == ob && rank[q[0]] < rank[queues[best][0]]) {
				best = team
			}
		}
		if !found {
			return nil
		}
		g := queues[best][0]
		queues[best] = queues[best][1:]
		return g
	}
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
// still waiting: it was skipped by that much. An overtake by a gang from another
// team that was owed more GPUs (shares, as the cycle started) is not counted:
// fair share entitled that team to go first, so it is not starvation. Same-team
// overtakes always count. With fair share off, shares is nil and all count.
func (sc *Scheduler) tally(started, waiting []*Gang, shares map[string]TeamShare) {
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
			if st.Job.Created <= w.Job.Created {
				continue // not newer, so not an overtake
			}
			if st.Job.Queue != w.Job.Queue && shares != nil &&
				shares[st.Job.Queue].Owed() > shares[w.Job.Queue].Owed() {
				continue // fair share let a team that was owed more go first
			}
			sc.skipped[w.Job.ID] += st.GPUs()
		}
	}
}

// Skipped returns a copy of the starvation tally: per waiting job, the GPUs of newer
// jobs that started ahead of it. A real cluster saves it on the job so a new leader
// can restore it (see RestoreSkipped).
func (sc *Scheduler) Skipped() map[string]int64 { return maps.Clone(sc.skipped) }

// RestoreSkipped loads a tally saved earlier, for example by a previous leader. A
// job's tally only ever goes up this way: the larger of the two values is kept.
func (sc *Scheduler) RestoreSkipped(saved map[string]int64) {
	for id, gpus := range saved {
		if sc.skipped == nil {
			sc.skipped = map[string]int64{}
		}
		sc.skipped[id] = max(sc.skipped[id], gpus)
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
	return holdAmong(s.Nodes, g)
}

// holdInOneRack is holdFor limited to a single rack: the emptiest rack whose
// machines can fit the whole gang. Returns nil if no single rack can.
func holdInOneRack(s *Snapshot, g *Gang) map[string]bool {
	racks := racksByFreeGPUs(s)
	slices.Reverse(racks) // emptiest first
	for _, rack := range racks {
		in := slices.DeleteFunc(slices.Clone(s.Nodes), func(n *NodeInfo) bool { return n.Node.Rack != rack })
		if held := holdAmong(in, g); held != nil {
			return held
		}
	}
	return nil
}

// holdAmong picks machines for g from nodes, emptiest first, until their full
// capacity covers every task, or returns nil if they cannot.
func holdAmong(candidates []*NodeInfo, g *Gang) map[string]bool {
	t := g.Tasks[0]
	nodes := slices.Clone(candidates)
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

// PlaceGangInOneRack places g like PlaceGang, but first tries to fit the whole gang
// inside a single rack. Racks are tried from the fewest free GPUs to the most, so
// partly used racks fill up first. If no single rack fits, it places the gang
// anywhere it fits. Single-pod gangs skip straight to PlaceGang: one pod is always
// on one machine, which is already the closest it can be.
func PlaceGangInOneRack(s *Snapshot, g *Gang, pick NodePicker) ([]Binding, int, bool) {
	if len(g.Tasks) == 1 {
		return PlaceGang(s, g, pick)
	}
	for _, rack := range racksByFreeGPUs(s) {
		if b, fitted, ok := PlaceGang(s, g, onlyIn(rack, pick)); ok {
			return b, fitted, true
		}
	}
	return PlaceGang(s, g, pick)
}

// placeInOneRackOnly is PlaceGangInOneRack without the fallback: the gang is placed
// inside a single rack or not at all. fitted is the best any rack managed.
func placeInOneRackOnly(s *Snapshot, g *Gang, pick NodePicker) ([]Binding, int, bool) {
	best := 0
	for _, rack := range racksByFreeGPUs(s) {
		b, fitted, ok := PlaceGang(s, g, onlyIn(rack, pick))
		if ok {
			return b, fitted, true
		}
		best = max(best, fitted)
	}
	return nil, best, false
}

// racksByFreeGPUs lists racks from the fewest free GPUs to the most, ties by name.
func racksByFreeGPUs(s *Snapshot) []string {
	free := map[string]int64{}
	for _, n := range s.Nodes {
		free[n.Node.Rack] += n.Free().GPU
	}
	racks := make([]string, 0, len(free))
	for r := range free {
		racks = append(racks, r)
	}
	slices.SortFunc(racks, func(a, b string) int { return cmp.Or(cmp.Compare(free[a], free[b]), strings.Compare(a, b)) })
	return racks
}

// onlyIn wraps pick so it only considers machines in the given rack.
func onlyIn(rack string, pick NodePicker) NodePicker {
	return func(s *Snapshot, t *Task) *NodeInfo {
		view := *s
		view.Nodes = slices.DeleteFunc(slices.Clone(s.Nodes), func(n *NodeInfo) bool { return n.Node.Rack != rack })
		return pick(&view, t)
	}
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
