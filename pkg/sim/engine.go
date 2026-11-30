// Package sim replays GPU workloads through any core.Policy one tick at a time.
// The browser dashboard and the gpusim benchmark both drive this engine.
//
// Workload semantics:
//   - A job only makes progress while all of its pods are placed (distributed
//     training blocks at rendezvous until every rank is up). GPUs held by a
//     partially placed job are "stranded": allocated but doing no work.
//   - A job's pods are created together, one job after another, as the Kubernetes
//     Job controller does (checked on a real cluster: hack/validate-baseline.sh).
//     SetInterleavedPods creates the pods of jobs arriving in the same tick
//     alternately instead, as a training operator or several users creating pods
//     at once would; that is what makes the default scheduler deadlock.
//   - An evicted job keeps its progress, as if it resumes from a checkpoint,
//     unless SetEvictionCost says each eviction loses some recent work.
//   - A job whose pods span several racks can run slower, because every training
//     step waits on the slower links between racks (SetCrossRackPenalty). Off by
//     default, so results only include it when a run asks for it.
//     This favors the baseline, which is the side we must not be unfair to.
package sim

import (
	"cmp"
	"fmt"
	"math"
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

// jobRun is the simulator's bookkeeping for one job: its spec, its pods once it has
// arrived, how many are placed, and how far along it is.
type jobRun struct {
	spec    JobSpec
	job     *core.Job
	placed  int
	work    int64 // progress in workUnits; one tick at full speed adds workUnit
	started int64 // first tick it was fully placed, -1 if never
	// startRacks is how many racks its pods spanned when it started.
	startRacks int
	finished   int64 // -1 until done
	evictions  int
	reason     string
}

// state works out where the job is in its life from its counters.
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
	// crossRackPenalty is the share of speed lost per extra rack a job spans.
	crossRackPenalty float64
	// interleavedPods creates same-tick arrivals' pods alternately (see SetInterleavedPods).
	interleavedPods bool
	// stuck is set when the run can never progress again (see Stuck).
	stuck bool
	// evictionCost is the ticks of progress a job loses each time it is evicted.
	evictionCost int64
	// held is the latest decision's machines saved for a protected job, for the frame.
	held map[string]string
}

// SetInterleavedPods makes the pods of jobs arriving in the same tick be created
// alternately (pod 0 of each job, then pod 1 of each, ...) rather than one job's
// pods after another's.
func (e *Engine) SetInterleavedPods(on bool) { e.interleavedPods = on }

// createPod creates pod i of job j and queues it.
func (e *Engine) createPod(j *jobRun, i int) {
	t := &core.Task{
		ID: fmt.Sprintf("%s-%d", j.spec.ID, i), Job: j.spec.ID, Queue: j.spec.Queue,
		Priority: j.spec.Priority, Request: j.spec.PerPod, NodeSelector: j.spec.NodeSelector,
		Created: e.now, Seq: e.seq,
	}
	e.seq++
	j.job.Tasks = append(j.job.Tasks, t)
	e.taskJob[t.ID] = j
	e.pending[t.ID] = t
}

// NewForScenario builds an engine for a scenario with its settings applied.
func NewForScenario(sc Scenario, p core.Policy) (*Engine, error) {
	e, err := New(sc.Nodes, sc.Jobs, p)
	if err != nil {
		return nil, err
	}
	e.SetInterleavedPods(sc.InterleavedPods)
	return e, nil
}

// Stuck reports whether the run can never progress again: jobs are left, none is
// running (so nothing will free GPUs), none is still to arrive, and the last step
// placed, started, evicted and finished nothing. A deadlock, in other words.
func (e *Engine) Stuck() bool { return e.stuck }

// checkStuck decides, at the end of a step, whether the run is deadlocked (see Stuck).
func (e *Engine) checkStuck(f Frame) bool {
	if e.Done() {
		return false
	}
	for _, ev := range f.Events {
		switch ev.Kind {
		case "bind", "evict", "start", "finish":
			return false
		}
	}
	for _, j := range e.jobs {
		if j.finished >= 0 {
			continue
		}
		if j.job == nil || j.state() == JobRunning {
			return false
		}
	}
	return true
}

// workUnit is one tick of progress at full speed. Finer units let a slowed job
// make a fraction of a tick's progress.
const workUnit = 1000

// SetEvictionCost makes every eviction cost a job up to ticks of progress: the
// work since its last checkpoint, plus restarting. 0 (the default) means evicted
// jobs resume exactly where they stopped. Lost work is taken out of utilization.
func (e *Engine) SetEvictionCost(ticks int64) error {
	if ticks < 0 {
		return fmt.Errorf("eviction cost %d must not be negative", ticks)
	}
	e.evictionCost = ticks
	return nil
}

// SetCrossRackPenalty makes jobs spanning several racks slower: speed is
// multiplied by (1 - p) for each rack beyond the first. 0 (the default) means
// placement never affects speed.
func (e *Engine) SetCrossRackPenalty(p float64) error {
	if p < 0 || p >= 1 {
		return fmt.Errorf("cross-rack penalty %v must be in [0, 1)", p)
	}
	e.crossRackPenalty = p
	return nil
}

// speed is the work a running job does this tick, in workUnits.
func (e *Engine) speed(j *jobRun) int64 {
	if e.crossRackPenalty == 0 {
		return workUnit
	}
	return int64(math.Round(workUnit * math.Pow(1-e.crossRackPenalty, float64(len(e.racksOf(j))-1))))
}

// totals are running sums over the whole run, used by Summary.
type totals struct {
	gpuTicks      int64
	activeWork    int64 // GPU-ticks of useful work, in workUnits
	lostWork      int64 // GPU-ticks of work thrown away by evictions, in workUnits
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
	if e.interleavedPods {
		// Pod i of every arriving job, then pod i+1 of every job, and so on.
		for i := 0; len(arriving) > 0; i++ {
			var still []*jobRun
			for _, j := range arriving {
				e.createPod(j, i)
				if i+1 < j.spec.Pods {
					still = append(still, j)
				}
			}
			arriving = still
		}
	} else {
		for _, j := range arriving {
			for i := range j.spec.Pods {
				e.createPod(j, i)
			}
		}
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
	e.held = d.Held

	// 3. Evictions, then bindings. A job loses work once per eviction, however
	// many of its pods go.
	lostThisStep := map[*jobRun]bool{}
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
		if e.evictionCost > 0 && !lostThisStep[j] {
			lostThisStep[j] = true
			lost := min(j.work, e.evictionCost*workUnit)
			j.work -= lost
			e.totals.activeWork -= j.spec.GPUs() * lost
			e.totals.lostWork += j.spec.GPUs() * lost
		}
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
				j.startRacks = len(e.racksOf(j))
				ev("start", j.spec.ID, "", "", fmt.Sprintf("waited %d tick(s)", e.now-j.spec.Arrival))
			}
			// Useful work, not busy time: a slowed job keeps GPUs busy longer for the
			// same result, which must not count as higher utilization.
			sp := e.speed(j)
			j.work += sp
			e.totals.activeWork += j.spec.GPUs() * sp
		case JobPartial:
			e.totals.strandedTicks += j.spec.PerPod.GPU * int64(j.placed)
		}
	}
	frame := e.frame(events) // capture before finished jobs release their GPUs
	for _, j := range e.jobs {
		if j.state() == JobRunning && j.work >= j.spec.Duration*workUnit {
			for _, t := range j.job.Tasks {
				_ = e.snap.Remove(t.ID)
			}
			j.placed = 0
			j.finished = e.now
			frame.Events = append(frame.Events, Event{Time: e.now, Kind: "finish", Job: j.spec.ID})
		}
	}
	e.totals.gpuTicks += e.snap.TotalCapacity().GPU
	e.stuck = e.checkStuck(frame)
	e.now++
	return frame
}

// Run steps until all jobs finish, the run is stuck, or maxTicks pass, and
// summarizes the run.
func (e *Engine) Run(maxTicks int64) Summary {
	for !e.Done() && !e.stuck && e.now < maxTicks {
		e.Step()
	}
	return e.Summary()
}
