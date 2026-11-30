package core

// Gang-aware preemption: choosing which running jobs to evict so a waiting gang
// fits. Victims are always whole jobs, never single pods, because evicting part of
// a training job leaves its other pods holding GPUs and doing nothing.

import (
	"cmp"
	"slices"
)

// RunningJob is a job with pods placed in the snapshot, as a preemption candidate.
type RunningJob struct {
	ID       string
	Queue    string
	Priority int32
	Created  int64
	Tasks    []*Task
}

// GPUs is the GPUs the job's placed pods hold.
func (j *RunningJob) GPUs() int64 {
	var n int64
	for _, t := range j.Tasks {
		n += t.Request.GPU
	}
	return n
}

// RunningJobs groups the snapshot's placed pods by job, in ID order. Pods with no
// job are a job of their own.
func RunningJobs(s *Snapshot) []*RunningJob {
	byID := map[string]*RunningJob{}
	for _, n := range s.Nodes {
		for _, t := range n.Tasks() {
			id := t.Job
			if id == "" {
				id = "task/" + t.ID
			}
			j := byID[id]
			if j == nil {
				j = &RunningJob{ID: id, Queue: t.Queue, Priority: t.Priority, Created: t.Created}
				byID[id] = j
			}
			j.Tasks = append(j.Tasks, t)
		}
	}
	out := make([]*RunningJob, 0, len(byID))
	for _, j := range byID {
		out = append(out, j)
	}
	slices.SortFunc(out, func(a, b *RunningJob) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// VictimOrder decides which costs matter most when choosing victims.
type VictimOrder int

const (
	// PriorityFirst (the default) evicts the lowest priority first and only opens
	// up a higher priority level when the lower ones cannot make room; size and age
	// only break ties. This is what the jobs' owners asked for by setting priorities.
	PriorityFirst VictimOrder = iota
	// SizeFirst evicts the fewest GPUs first across all eligible priorities, with
	// priority and age only breaking ties: less disruption, but a small job of
	// higher priority can go before a big one of lower priority.
	SizeFirst
)

// FitTest reports how many of a gang's pods fit on s and whether all of them do.
// It must not change s.
type FitTest func(s *Snapshot) (fitted int, ok bool)

// ChooseVictims picks the cheapest set of whole jobs to evict from s so that the
// waiting gang fits, according to fits. Only candidates may be evicted. It returns
// nil, false if evicting every candidate would still not make room.
//
// Cost, most important first:
//  1. Priority. Candidates are tried one priority level at a time, lowest first,
//     and a higher level is only opened up if the lower ones cannot make room.
//  2. Placement. Victims are added one at a time, always the one that helps most:
//     the waiting gang fits right away, or else more of its pods fit. Each check is
//     a real trial placement, so where the freed GPUs are counts, not just how many.
//  3. Size, then age. Ties go to the victim with fewer GPUs, then the newest one,
//     which has done the least work.
//
// Finally any victim that turned out unnecessary is spared, most expensive first.
// With order SizeFirst, step 1 is skipped and step 3 compares GPUs before priority.
func ChooseVictims(s *Snapshot, candidates []*RunningJob, fits FitTest, order VictimOrder) ([]*RunningJob, bool) {
	if _, ok := fits(s); ok {
		return nil, true // nothing to evict
	}
	cost := cheaper
	if order == SizeFirst {
		cost = smaller
		return chooseAmong(s, candidates, fits, cost) // all eligible levels at once
	}
	levels := make([]int32, 0, len(candidates))
	for _, c := range candidates {
		levels = append(levels, c.Priority)
	}
	slices.Sort(levels)
	levels = slices.Compact(levels)

	for _, level := range levels {
		var allowed []*RunningJob
		for _, c := range candidates {
			if c.Priority <= level {
				allowed = append(allowed, c)
			}
		}
		if victims, ok := chooseAmong(s, allowed, fits, cost); ok {
			return victims, true
		}
	}
	return nil, false
}

// chooseAmong is ChooseVictims for one fixed set of allowed victims, using cost to
// break ties between equally helpful victims and to decide who is spared first.
func chooseAmong(s *Snapshot, allowed []*RunningJob, fits FitTest, cost func(a, b *RunningJob) int) ([]*RunningJob, bool) {
	var chosen []*RunningJob
	remaining := slices.Clone(allowed)
	for {
		var best *RunningJob
		bestFitted, bestOK := -1, false
		for _, c := range remaining {
			fitted, ok := fits(without(s, append(slices.Clone(chosen), c)))
			if better(ok, fitted, c, bestOK, bestFitted, best, cost) {
				best, bestFitted, bestOK = c, fitted, ok
			}
		}
		if best == nil {
			return nil, false // ran out of candidates before the gang fit
		}
		chosen = append(chosen, best)
		remaining = slices.DeleteFunc(remaining, func(c *RunningJob) bool { return c == best })
		if bestOK {
			break
		}
	}
	// Spare anyone not needed, trying the most expensive victims first.
	slices.SortStableFunc(chosen, func(a, b *RunningJob) int { return cost(b, a) })
	for i := 0; i < len(chosen); {
		rest := slices.Delete(slices.Clone(chosen), i, i+1)
		if _, ok := fits(without(s, rest)); ok {
			chosen = rest
			continue
		}
		i++
	}
	return chosen, true
}

// better reports whether evicting c (giving fitted, ok) beats the best so far.
func better(ok bool, fitted int, c *RunningJob, bestOK bool, bestFitted int, best *RunningJob,
	cost func(a, b *RunningJob) int) bool {
	switch {
	case best == nil:
		return true
	case ok != bestOK:
		return ok
	case fitted != bestFitted:
		return fitted > bestFitted
	}
	return cost(c, best) < 0
}

// cheaper orders victims by cost to evict: lower priority, then fewer GPUs, then
// newer (less work lost), then ID for a stable result.
func cheaper(a, b *RunningJob) int {
	return cmp.Or(
		cmp.Compare(a.Priority, b.Priority),
		cmp.Compare(a.GPUs(), b.GPUs()),
		cmp.Compare(b.Created, a.Created),
		cmp.Compare(a.ID, b.ID),
	)
}

// smaller orders victims for SizeFirst: fewer GPUs, then lower priority, then
// newer, then ID.
func smaller(a, b *RunningJob) int {
	return cmp.Or(
		cmp.Compare(a.GPUs(), b.GPUs()),
		cmp.Compare(a.Priority, b.Priority),
		cmp.Compare(b.Created, a.Created),
		cmp.Compare(a.ID, b.ID),
	)
}

// without returns a copy of s with every pod of the given jobs removed.
func without(s *Snapshot, jobs []*RunningJob) *Snapshot {
	c := s.Clone()
	for _, j := range jobs {
		for _, t := range j.Tasks {
			_ = c.Remove(t.ID)
		}
	}
	return c
}
