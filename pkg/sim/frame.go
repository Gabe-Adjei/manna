package sim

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
}

// JobView is one job as the UI lists it.
type JobView struct {
	ID        string   `json:"id"`
	Queue     string   `json:"queue"`
	Priority  int32    `json:"priority"`
	State     JobState `json:"state"`
	Pods      int      `json:"pods"`
	Placed    int      `json:"placed"`
	GPUs      int64    `json:"gpus"`
	Arrival   int64    `json:"arrival"`
	Progress  int64    `json:"progress"`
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
		f.Nodes = append(f.Nodes, NodeView{Name: n.Node.Name, Rack: n.Node.Rack, GPUs: owners})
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
			Progress: j.progress, Duration: j.spec.Duration, Evictions: j.evictions,
			Racks: e.racksOf(j), Reason: j.reason,
		})
	}
	return f
}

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
	StrandedGPUTicks int64   `json:"strandedGPUTicks"`
	MeanWait         float64 `json:"meanWait"`
	P50Wait          int64   `json:"p50Wait"`
	P95Wait          int64   `json:"p95Wait"`
}

// Summary reports on the run so far.
func (e *Engine) Summary() Summary {
	s := Summary{Policy: e.policy.Name(), Ticks: e.now, Jobs: len(e.jobs), Evictions: e.totals.evictions,
		StrandedGPUTicks: e.totals.strandedTicks}
	if e.totals.gpuTicks > 0 {
		s.Utilization = float64(e.totals.activeTicks) / float64(e.totals.gpuTicks)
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
