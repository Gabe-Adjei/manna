package core

// Gang scheduling: a job's pods are placed all together or not at all. PlaceGang
// tries the whole gang on a copy of the snapshot and only commits if every pod fits.

import (
	"cmp"
	"fmt"
	"slices"
)

// Gang is the pending part of one job, placed all together or not at all.
type Gang struct {
	Job   *Job
	Tasks []*Task // pending tasks, in creation order
}

// GPUs is the GPU request of the gang's pending tasks.
func (g *Gang) GPUs() int64 {
	var n int64
	for _, t := range g.Tasks {
		n += t.Request.GPU
	}
	return n
}

// GangReasonPrefix starts every pending message about a gang that did not fit,
// so front ends can tell it apart from per-pod reasons.
const GangReasonPrefix = "gang:"

// Gangs groups pending tasks by job. Tasks whose job is unknown form gangs of one.
// The result is ordered: priority desc, then job creation, then first task's Seq.
func Gangs(pending []*Task, jobs map[string]*Job) []*Gang {
	byJob := map[string]*Gang{}
	var out []*Gang
	for _, t := range pending {
		key := t.Job
		j := jobs[t.Job]
		if j == nil {
			key = "task/" + t.ID
			j = &Job{ID: t.Job, Queue: t.Queue, Priority: t.Priority, MinMember: 1, Created: t.Created, Tasks: []*Task{t}}
		}
		g := byJob[key]
		if g == nil {
			g = &Gang{Job: j}
			byJob[key] = g
			out = append(out, g)
		}
		g.Tasks = append(g.Tasks, t)
	}
	for _, g := range out {
		slices.SortStableFunc(g.Tasks, func(a, b *Task) int { return cmp.Compare(a.Seq, b.Seq) })
	}
	slices.SortStableFunc(out, func(a, b *Gang) int {
		return cmp.Or(
			cmp.Compare(b.Job.Priority, a.Job.Priority),
			cmp.Compare(a.Job.Created, b.Job.Created),
			cmp.Compare(a.Tasks[0].Seq, b.Tasks[0].Seq),
		)
	})
	return out
}

// NodePicker chooses a node for t among those where it fits, or returns nil.
type NodePicker func(s *Snapshot, t *Task) *NodeInfo

// PlaceGang tries to place every task of g on s using pick. On success it
// assigns them in s and returns the bindings. On failure s is left untouched and
// the result says how many tasks would have fit, for the pending message.
func PlaceGang(s *Snapshot, g *Gang, pick NodePicker) (bindings []Binding, fitted int, ok bool) {
	trial := s.Clone()
	for _, t := range g.Tasks {
		n := pick(trial, t)
		if n == nil {
			return nil, fitted, false
		}
		if err := trial.Assign(t, n.Node.Name); err != nil {
			panic(err) // pick only returns nodes where t fits
		}
		bindings = append(bindings, Binding{TaskID: t.ID, Node: n.Node.Name})
		fitted++
	}
	for i, b := range bindings { // bindings[i] is g.Tasks[i]
		if err := s.Assign(g.Tasks[i], b.Node); err != nil {
			panic(err) // the trial on a clone succeeded, so the real one must too
		}
	}
	return bindings, fitted, true
}

// GangReason explains why g is waiting, in the form
// "gang: all 4 pods must start together; only 3 fit now. 24 GPUs free, each pod needs 8 on one node."
func GangReason(s *Snapshot, g *Gang, fitted int) string {
	var free int64
	for _, n := range s.Nodes {
		free += n.Free().GPU
	}
	per := g.Tasks[0].Request.GPU
	if len(g.Tasks) == 1 {
		return fmt.Sprintf("%s the pod needs %d GPU(s) on one node; %d GPUs free in total.", GangReasonPrefix, per, free)
	}
	return fmt.Sprintf("%s all %d pods must start together; only %d fit now. %d GPUs free, each pod needs %d on one node.",
		GangReasonPrefix, len(g.Tasks), fitted, free, per)
}
