package core

// The basic objects every scheduler works with: resources, nodes (machines),
// tasks (pods) and jobs (groups of pods that must run together).

import "fmt"

// Resources is an amount of schedulable resources. GPU counts whole devices.
type Resources struct {
	GPU      int64 `json:"gpu"`
	MilliCPU int64 `json:"milliCPU"`
	MemoryMB int64 `json:"memoryMB"`
}

// Add returns r + o.
func (r Resources) Add(o Resources) Resources {
	return Resources{r.GPU + o.GPU, r.MilliCPU + o.MilliCPU, r.MemoryMB + o.MemoryMB}
}

// Sub returns r - o.
func (r Resources) Sub(o Resources) Resources {
	return Resources{r.GPU - o.GPU, r.MilliCPU - o.MilliCPU, r.MemoryMB - o.MemoryMB}
}

// Scale returns r multiplied by n.
func (r Resources) Scale(n int64) Resources {
	return Resources{r.GPU * n, r.MilliCPU * n, r.MemoryMB * n}
}

// LessEqual reports whether every dimension of r is <= the same dimension of o.
func (r Resources) LessEqual(o Resources) bool {
	return r.GPU <= o.GPU && r.MilliCPU <= o.MilliCPU && r.MemoryMB <= o.MemoryMB
}

// String prints resources compactly, for logs and test failures.
func (r Resources) String() string {
	return fmt.Sprintf("gpu=%d cpu=%dm mem=%dMi", r.GPU, r.MilliCPU, r.MemoryMB)
}

// Node is a schedulable machine. Capacity is what Kubernetes calls allocatable.
type Node struct {
	Name          string            `json:"name"`
	Rack          string            `json:"rack"`
	NVLinkDomain  string            `json:"nvlinkDomain"`
	GPUModel      string            `json:"gpuModel"`
	Labels        map[string]string `json:"labels,omitempty"`
	Capacity      Resources         `json:"capacity"`
	Unschedulable bool              `json:"unschedulable,omitempty"`
}

// Task is one pod. Tasks are immutable once created; placement lives in Snapshot.
type Task struct {
	ID           string            `json:"id"`
	Job          string            `json:"job"`
	Queue        string            `json:"queue"`
	Priority     int32             `json:"priority"`
	Request      Resources         `json:"request"`
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	// Created is when the pod was created, in simulation ticks or unix seconds.
	Created int64 `json:"created"`
	// Seq breaks ties between tasks created at the same time, in creation order.
	Seq int64 `json:"seq"`
	// Leaving marks a placed pod that is shutting down (say, after an eviction). It
	// still holds its resources until it is gone, but it is never chosen as a victim
	// again, and preemption counts its resources as about to be free.
	Leaving bool `json:"leaving,omitempty"`
}

// Job is a group of tasks that only does useful work when MinMember of them run.
// Distributed training is the canonical example: every rank must be up for all-reduce.
type Job struct {
	ID        string  `json:"id"`
	Queue     string  `json:"queue"`
	Priority  int32   `json:"priority"`
	MinMember int     `json:"minMember"`
	Created   int64   `json:"created"`
	Tasks     []*Task `json:"-"`
}

// GPUs is the total GPU request of the job's tasks.
func (j *Job) GPUs() int64 {
	var n int64
	for _, t := range j.Tasks {
		n += t.Request.GPU
	}
	return n
}
