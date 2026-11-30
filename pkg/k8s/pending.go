package k8s

// Reading the waiting pods: pods that asked for this scheduler become tasks, grouped
// into jobs (gangs) by their gang label.

import (
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// Work is what the scheduler has to do this cycle.
type Work struct {
	// Pending are the waiting pods of complete gangs, ready to be scheduled.
	Pending []*core.Task
	// Jobs describes every job with a pod in Pending, by job key.
	Jobs map[string]*core.Job
	// Incomplete explains, per waiting pod left out, why: its gang does not have all
	// of its pods yet. Scheduling part of a gang would strand GPUs.
	Incomplete map[string]string
	// Skipped is the starvation tally saved on waiting pods, per job (see SkippedAnn).
	Skipped map[string]int64
}

// Waiting reports whether a pod is ours to schedule: it asked for schedulerName,
// is not on a node yet, and is not being deleted.
func Waiting(p *corev1.Pod, schedulerName string) bool {
	return p.Spec.SchedulerName == schedulerName && p.Spec.NodeName == "" &&
		p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodPending
}

// FindWork collects the waiting pods that asked for schedulerName and groups them
// into jobs. A gang counts its running pods too, so a gang that lost a pod (say, to
// a node failure) can place the replacement. A gang whose pods do not all exist yet
// (fewer than its gang-min-members annotation) is left out until they do. pods
// should be every pod in the cluster, as for BuildSnapshot, so task sequence numbers
// match.
func FindWork(pods []*corev1.Pod, schedulerName string) Work {
	w := Work{Jobs: map[string]*core.Job{}, Incomplete: map[string]string{}, Skipped: map[string]int64{}}
	type gang struct {
		job     *core.Job
		members int // pods that exist and are not finished: running or waiting
		want    int // from the annotation, 0 if not set
		waiting []*core.Task
	}
	gangs := map[string]*gang{}
	var order []string
	for i, p := range ordered(pods) {
		if p.Spec.SchedulerName != schedulerName || p.DeletionTimestamp != nil ||
			p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		t := TaskFrom(p, int64(i))
		g := gangs[t.Job]
		if g == nil {
			g = &gang{job: &core.Job{ID: t.Job, Queue: t.Queue, Priority: t.Priority, Created: t.Created}}
			gangs[t.Job] = g
			order = append(order, t.Job)
		}
		g.members++
		g.job.Tasks = append(g.job.Tasks, t)
		g.job.Priority = max(g.job.Priority, t.Priority)
		g.job.Created = min(g.job.Created, t.Created)
		if n, err := strconv.Atoi(p.Annotations[GangMinMemberAnn]); err == nil && n > g.want {
			g.want = n
		}
		if Waiting(p, schedulerName) {
			g.waiting = append(g.waiting, t)
			if n, err := strconv.ParseInt(p.Annotations[SkippedAnn], 10, 64); err == nil && n > w.Skipped[t.Job] {
				w.Skipped[t.Job] = n
			}
		}
	}
	for _, id := range order {
		g := gangs[id]
		if len(g.waiting) == 0 {
			continue
		}
		g.job.MinMember = max(g.want, g.members)
		if g.members < g.want {
			for _, t := range g.waiting {
				w.Incomplete[t.ID] = fmt.Sprintf("gang %s has %d of its %d pods so far; waiting for the rest "+
					"to be created before placing any, so no GPUs sit idle", id, g.members, g.want)
			}
			continue
		}
		w.Jobs[id] = g.job
		w.Pending = append(w.Pending, g.waiting...)
	}
	return w
}
