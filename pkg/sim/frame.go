package sim

// What the simulator reports: a Frame after every step (cluster, jobs, metrics,
// events) and a Summary and per-job results for a whole run.

import (
	"cmp"
	"slices"
)

// Event is something that happened during a tick.
type Event struct {
	Time int64  `json:"time"`
	Kind string `json:"kind"` // arrive, bind, evict, start, finish, error
	Job  string `json:"job,omitempty"`
	Task string `json:"task,omitempty"`
	Node string `json:"node,omitempty"`
	Msg  string `json:"msg,omitempty"`
}

// NodeView is one node as the UI draws it.
type NodeView struct {
	Name string   `json:"name"`
	Rack string   `json:"rack"`
	GPUs []string `json:"gpus"` // job ID per device, "" if free
	// HeldFor is the job this machine is being saved for, if the scheduler is
	// holding it for a protected job; nothing new starts on it meanwhile.
	HeldFor string `json:"heldFor,omitempty"`
}

// JobView is one job as the UI lists it.
type JobView struct {
	ID       string   `json:"id"`
	Queue    string   `json:"queue"`
	Priority int32    `json:"priority"`
	State    JobState `json:"state"`
	Pods     int      `json:"pods"`
	Placed   int      `json:"placed"`
	GPUs     int64    `json:"gpus"`
	Arrival  int64    `json:"arrival"`
	Progress int64    `json:"progress"` // whole ticks of work done
	// Speed is the share of full speed a running job makes, below 1 when its pods
	// span several racks and a cross-rack penalty is set. Omitted at full speed.
	Speed     float64  `json:"speed,omitempty"`
	Duration  int64    `json:"duration"`
	Evictions int      `json:"evictions"`
	Racks     []string `json:"racks"` // racks its pods landed on
	Reason    string   `json:"reason,omitempty"`
}

// Metrics is a point-in-time view of cluster health.
type Metrics struct {
	TotalGPUs     int64 `json:"totalGPUs"`
	AllocatedGPUs int64 `json:"allocatedGPUs"`
	ActiveGPUs    int64 `json:"activeGPUs"`   // held by jobs with every pod placed
	StrandedGPUs  int64 `json:"strandedGPUs"` // held by partially placed jobs
	FreeGPUs      int64 `json:"freeGPUs"`
	// FragmentedGPUs are free GPUs on partly used nodes: unusable by a full-node pod.
	FragmentedGPUs int64 `json:"fragmentedGPUs"`
	PendingJobs    int   `json:"pendingJobs"`
	PartialJobs    int   `json:"partialJobs"`
	RunningJobs    int   `json:"runningJobs"`
	DoneJobs       int   `json:"doneJobs"`
}

// Frame is the full state after one tick.
type Frame struct {
	Time    int64      `json:"time"`
	Policy  string     `json:"policy"`
	Nodes   []NodeView `json:"nodes"`
	Jobs    []JobView  `json:"jobs"`
	Metrics Metrics    `json:"metrics"`
	Events  []Event    `json:"events"`
}

// frame takes a picture of the cluster and every job at the end of a step, for the
// dashboard and for tests.
func (e *Engine) frame(events []Event) Frame {
	f := Frame{Time: e.now, Policy: e.policy.Name(), Events: events}
	m := &f.Metrics
	for _, n := range e.snap.Nodes {
		owners := n.GPUOwners()
		for i, task := range owners {
			if task != "" {
				owners[i] = e.taskJob[task].spec.ID
			}
		}
		f.Nodes = append(f.Nodes, NodeView{Name: n.Node.Name, Rack: n.Node.Rack, GPUs: owners, HeldFor: e.held[n.Node.Name]})
		free := n.Free().GPU
		m.TotalGPUs += n.Node.Capacity.GPU
		m.FreeGPUs += free
		if free < n.Node.Capacity.GPU {
			m.FragmentedGPUs += free
		}
	}
	m.AllocatedGPUs = m.TotalGPUs - m.FreeGPUs
	for _, j := range e.jobs {
		st := j.state()
		switch st {
		case JobWaiting:
			continue
		case JobPending:
			m.PendingJobs++
		case JobPartial:
			m.PartialJobs++
			m.StrandedGPUs += j.spec.PerPod.GPU * int64(j.placed)
		case JobRunning:
			m.RunningJobs++
			m.ActiveGPUs += j.spec.GPUs()
		case JobDone:
			m.DoneJobs++
		}
		f.Jobs = append(f.Jobs, JobView{
			ID: j.spec.ID, Queue: j.spec.Queue, Priority: j.spec.Priority, State: st,
			Pods: j.spec.Pods, Placed: j.placed, GPUs: j.spec.GPUs(), Arrival: j.spec.Arrival,
			Progress: j.work / workUnit, Duration: j.spec.Duration, Evictions: j.evictions,
			Racks: e.racksOf(j), Reason: j.reason, Speed: e.speedShown(j, st),
		})
	}
	return f
}

// speedShown is the job speed reported to the dashboard: only for running jobs that
// are slowed down, otherwise 0 so the field is left out.
func (e *Engine) speedShown(j *jobRun, st JobState) float64 {
	if st != JobRunning {
		return 0
	}
	if sp := e.speed(j); sp < workUnit {
		return float64(sp) / workUnit
	}
	return 0
}

// racksOf lists the racks the job's placed pods are on, sorted.
func (e *Engine) racksOf(j *jobRun) []string {
	if j.job == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, t := range j.job.Tasks {
		if p, ok := e.snap.Placement(t.ID); ok {
			seen[e.snap.Node(p.Node).Node.Rack] = true
		}
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}

// Summary aggregates a whole run.
type Summary struct {
	Policy    string `json:"policy"`
	Ticks     int64  `json:"ticks"`
	Jobs      int    `json:"jobs"`
	Finished  int    `json:"finished"`
	NeverRan  int    `json:"neverRan"`
	Evictions int    `json:"evictions"`
	// Utilization is GPU time spent in fully placed jobs over total GPU time.
	Utilization float64 `json:"utilization"`
	// StrandedGPUTicks is GPU time held by partially placed jobs.
	StrandedGPUTicks int64 `json:"strandedGPUTicks"`
	// Wait statistics cover only jobs that started. Read them next to NeverRan
	// and Stuck: a run where jobs never start can show short waits.
	MeanWait float64 `json:"meanWait"`
	P50Wait  int64   `json:"p50Wait"`
	P95Wait  int64   `json:"p95Wait"`
	// Stuck is true if the run deadlocked: jobs were left that could never start.
	Stuck bool `json:"stuck"`
	// LostGPUTicks is work thrown away by evictions (see SetEvictionCost).
	LostGPUTicks int64 `json:"lostGPUTicks"`
}

// JobResult is how one job fared in a run.
type JobResult struct {
	ID       string `json:"id"`
	Queue    string `json:"queue"` // the team that submitted it
	Priority int32  `json:"priority"`
	Pods     int    `json:"pods"`
	GPUs     int64  `json:"gpus"`
	// Wait is ticks from arrival until all pods were placed, or -1 if it never started.
	Wait int64 `json:"wait"`
	// StartRacks is how many racks its pods spanned when it started (0 if never).
	StartRacks int `json:"startRacks"`
	// Evictions is how many of its pods were evicted over the run.
	Evictions int `json:"evictions"`
}

// JobResults reports every job, in workload order.
func (e *Engine) JobResults() []JobResult {
	out := make([]JobResult, len(e.jobs))
	for i, j := range e.jobs {
		r := JobResult{ID: j.spec.ID, Queue: j.spec.Queue, Priority: j.spec.Priority, Pods: j.spec.Pods, GPUs: j.spec.GPUs(),
			Wait: -1, Evictions: j.evictions}
		if j.started >= 0 {
			r.Wait, r.StartRacks = j.started-j.spec.Arrival, j.startRacks
		}
		out[i] = r
	}
	return out
}

// Summary reports on the run so far.
func (e *Engine) Summary() Summary {
	s := Summary{Policy: e.policy.Name(), Ticks: e.now, Jobs: len(e.jobs), Evictions: e.totals.evictions,
		StrandedGPUTicks: e.totals.strandedTicks, Stuck: e.stuck, LostGPUTicks: e.totals.lostWork / workUnit}
	if e.totals.gpuTicks > 0 {
		s.Utilization = float64(e.totals.activeWork) / float64(e.totals.gpuTicks*workUnit)
	}
	var waits []int64
	for _, j := range e.jobs {
		if j.finished >= 0 {
			s.Finished++
		}
		if j.started >= 0 {
			waits = append(waits, j.started-j.spec.Arrival)
		} else {
			s.NeverRan++
		}
	}
	if len(waits) > 0 {
		slices.SortFunc(waits, cmp.Compare)
		var sum int64
		for _, w := range waits {
			sum += w
		}
		s.MeanWait = float64(sum) / float64(len(waits))
		s.P50Wait = waits[len(waits)/2]
		s.P95Wait = waits[min(len(waits)-1, len(waits)*95/100)]
	}
	return s
}
