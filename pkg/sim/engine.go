// Package sim replays GPU workloads through any core.Policy one tick at a time.
// The browser dashboard and the gpusim benchmark both drive this engine.
//
// Workload semantics:
//   - A job only makes progress while all of its pods are placed (distributed
//     training blocks at rendezvous until every rank is up). GPUs held by a
//     partially placed job are "stranded": allocated but doing no work.
//   - Pods of jobs arriving in the same tick are created round-robin, the way
//     several job controllers racing each other would create them.
//   - An evicted job keeps its progress, as if it resumes from a checkpoint.
//     This favors the baseline, which is the side we must not be unfair to.
package sim

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// JobSpec describes a job in a workload.
type JobSpec struct {
	ID           string            `json:"id"`
	Queue        string            `json:"queue"`
	Priority     int32             `json:"priority"`
	Arrival      int64             `json:"arrival"`
	Pods         int               `json:"pods"`
	PerPod       core.Resources    `json:"perPod"`
	Duration     int64             `json:"duration"`
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
}

// GPUs is the job's total GPU request.
func (j JobSpec) GPUs() int64 { return j.PerPod.GPU * int64(j.Pods) }

// JobState is where a job is in its lifecycle.
type JobState string

const (
	JobWaiting JobState = "waiting" // not arrived yet
	JobPending JobState = "pending" // arrived, no pods placed
	JobPartial JobState = "partial" // some pods placed: holding GPUs, doing nothing
	JobRunning JobState = "running" // all pods placed, making progress
	JobDone    JobState = "done"
)

type jobRun struct {
	spec      JobSpec
	job       *core.Job
	placed    int
	progress  int64
	started   int64 // first tick it was fully placed, -1 if never
	finished  int64 // -1 until done
	evictions int
	reason    string
}

func (j *jobRun) state() JobState {
	switch {
	case j.finished >= 0:
		return JobDone
	case j.job == nil:
		return JobWaiting
	case j.placed == 0:
		return JobPending
	case j.placed < len(j.job.Tasks):
		return JobPartial
	}
	return JobRunning
}

// Engine is a deterministic discrete-time simulator.
type Engine struct {
	policy  core.Policy
	snap    *core.Snapshot
	now     int64
	seq     int64
	jobs    []*jobRun
	byID    map[string]*jobRun
	taskJob map[string]*jobRun
	pending map[string]*core.Task
	totals  totals
}

type totals struct {
	gpuTicks      int64
	activeTicks   int64
	strandedTicks int64
	evictions     int
}

// New builds an engine for one policy over one workload.
func New(nodes []*core.Node, jobs []JobSpec, policy core.Policy) (*Engine, error) {
	e := &Engine{
		policy:  policy,
		snap:    core.NewSnapshot(nodes),
		byID:    map[string]*jobRun{},
		taskJob: map[string]*jobRun{},
		pending: map[string]*core.Task{},
	}
	for _, js := range jobs {
		if _, dup := e.byID[js.ID]; dup {
			return nil, fmt.Errorf("duplicate job id %q", js.ID)
		}
		if js.Pods < 1 || js.Duration < 1 {
			return nil, fmt.Errorf("job %q: pods and duration must be >= 1", js.ID)
		}
		r := &jobRun{spec: js, started: -1, finished: -1}
		e.jobs = append(e.jobs, r)
		e.byID[js.ID] = r
	}
	slices.SortStableFunc(e.jobs, func(a, b *jobRun) int { return cmp.Compare(a.spec.Arrival, b.spec.Arrival) })
	return e, nil
}

// Now is the current tick.
func (e *Engine) Now() int64 { return e.now }

// Done reports whether every job has finished.
func (e *Engine) Done() bool {
	for _, j := range e.jobs {
		if j.finished < 0 {
			return false
		}
	}
	return true
}

// Step advances one tick and returns what the cluster looks like at the end of it.
func (e *Engine) Step() Frame {
	var events []Event
	ev := func(kind, job, task, node, msg string) {
		events = append(events, Event{Time: e.now, Kind: kind, Job: job, Task: task, Node: node, Msg: msg})
	}

	// 1. Arrivals. Pods from jobs arriving together are created round-robin.
	var arriving []*jobRun
	for _, j := range e.jobs {
		if j.job == nil && j.spec.Arrival <= e.now {
			arriving = append(arriving, j)
		}
	}
	for _, j := range arriving {
		j.job = &core.Job{ID: j.spec.ID, Queue: j.spec.Queue, Priority: j.spec.Priority, MinMember: j.spec.Pods, Created: e.now}
		ev("arrive", j.spec.ID, "", "", fmt.Sprintf("%d pod(s) x %d GPU", j.spec.Pods, j.spec.PerPod.GPU))
	}
	for i := 0; len(arriving) > 0; i++ {
		var still []*jobRun
		for _, j := range arriving {
			t := &core.Task{
				ID: fmt.Sprintf("%s-%d", j.spec.ID, i), Job: j.spec.ID, Queue: j.spec.Queue,
				Priority: j.spec.Priority, Request: j.spec.PerPod, NodeSelector: j.spec.NodeSelector,
				Created: e.now, Seq: e.seq,
			}
			e.seq++
			j.job.Tasks = append(j.job.Tasks, t)
			e.taskJob[t.ID] = j
			e.pending[t.ID] = t
			if i+1 < j.spec.Pods {
				still = append(still, j)
			}
		}
		arriving = still
	}

	// 2. Schedule.
	pending := make([]*core.Task, 0, len(e.pending))
	for _, t := range e.pending {
		pending = append(pending, t)
	}
	slices.SortFunc(pending, func(a, b *core.Task) int { return cmp.Compare(a.Seq, b.Seq) })
	jobs := map[string]*core.Job{}
	for _, j := range e.jobs {
		if j.job != nil && j.finished < 0 {
			jobs[j.spec.ID] = j.job
		}
	}
	e.snap.Now = e.now
	d := e.policy.Schedule(e.snap, pending, jobs)

	// 3. Evictions, then bindings.
	for _, id := range d.Evictions {
		t := e.snap.Task(id)
		if t == nil {
			continue
		}
		p, _ := e.snap.Placement(id)
		_ = e.snap.Remove(id)
		j := e.taskJob[id]
		j.placed--
		j.evictions++
		e.totals.evictions++
		e.pending[id] = t
		ev("evict", j.spec.ID, id, p.Node, "preempted")
	}
	for _, b := range d.Bindings {
		t, ok := e.pending[b.TaskID]
		if !ok {
			continue
		}
		if err := e.snap.Assign(t, b.Node); err != nil {
			ev("error", t.Job, t.ID, b.Node, err.Error())
			continue
		}
		delete(e.pending, t.ID)
		e.taskJob[t.ID].placed++
		ev("bind", t.Job, t.ID, b.Node, "")
	}

	// 4. Progress, stranding and completion.
	for _, j := range e.jobs {
		j.reason = ""
		if j.job == nil || j.finished >= 0 {
			continue
		}
		for _, t := range j.job.Tasks {
			if r, ok := d.Pending[t.ID]; ok && j.reason == "" {
				j.reason = r
			}
		}
		switch j.state() {
		case JobRunning:
			if j.started < 0 {
				j.started = e.now
				ev("start", j.spec.ID, "", "", fmt.Sprintf("waited %d tick(s)", e.now-j.spec.Arrival))
			}
			j.progress++
			e.totals.activeTicks += j.spec.GPUs()
		case JobPartial:
			e.totals.strandedTicks += j.spec.PerPod.GPU * int64(j.placed)
		}
	}
	frame := e.frame(events) // capture before finished jobs release their GPUs
	for _, j := range e.jobs {
		if j.state() == JobRunning && j.progress >= j.spec.Duration {
			for _, t := range j.job.Tasks {
				_ = e.snap.Remove(t.ID)
			}
			j.placed = 0
			j.finished = e.now
			frame.Events = append(frame.Events, Event{Time: e.now, Kind: "finish", Job: j.spec.ID})
		}
	}
	e.totals.gpuTicks += e.snap.TotalCapacity().GPU
	e.now++
	return frame
}

// Run steps until all jobs finish or maxTicks pass, and summarizes the run.
func (e *Engine) Run(maxTicks int64) Summary {
	for !e.Done() && e.now < maxTicks {
		e.Step()
	}
	return e.Summary()
}
