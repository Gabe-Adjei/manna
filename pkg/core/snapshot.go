package core

// A Snapshot is the scheduler's picture of the cluster during one cycle: every node
// and which pod holds which GPU. Schedulers try ideas on a Clone and keep the real
// one untouched until they decide.

import (
	"fmt"
	"maps"
	"slices"
)

// NodeInfo is a node plus everything currently placed on it.
type NodeInfo struct {
	Node *Node
	Used Resources
	// gpus[i] is the ID of the task holding device i, or "" if free.
	gpus  []string
	tasks map[string]*Task
}

// Free returns the node's unallocated resources.
func (n *NodeInfo) Free() Resources { return n.Node.Capacity.Sub(n.Used) }

// GPUOwners returns, per device index, the ID of the task holding it ("" if free).
func (n *NodeInfo) GPUOwners() []string { return slices.Clone(n.gpus) }

// Tasks returns the tasks on the node, sorted by ID.
func (n *NodeInfo) Tasks() []*Task {
	out := slices.Collect(maps.Values(n.tasks))
	slices.SortFunc(out, func(a, b *Task) int { return compareStrings(a.ID, b.ID) })
	return out
}

// clone copies a node's placements so changes to the copy do not affect the original.
func (n *NodeInfo) clone() *NodeInfo {
	return &NodeInfo{Node: n.Node, Used: n.Used, gpus: slices.Clone(n.gpus), tasks: maps.Clone(n.tasks)}
}

// Placement is where a task runs and which GPU devices it holds.
type Placement struct {
	Node string `json:"node"`
	GPUs []int  `json:"gpus"`
}

// Snapshot is the cluster state a scheduler reasons about in one cycle.
// It is not safe for concurrent use; schedulers Clone it to try hypotheticals.
type Snapshot struct {
	// Now is the current time, in the same units as Task.Created and Job.Created.
	// Schedulers use it to tell how long a job has been waiting.
	Now        int64
	Nodes      []*NodeInfo
	byName     map[string]*NodeInfo
	placements map[string]Placement
	tasks      map[string]*Task
}

// NewSnapshot builds an empty snapshot over nodes, preserving their order.
func NewSnapshot(nodes []*Node) *Snapshot {
	s := &Snapshot{
		byName:     make(map[string]*NodeInfo, len(nodes)),
		placements: map[string]Placement{},
		tasks:      map[string]*Task{},
	}
	for _, n := range nodes {
		ni := &NodeInfo{Node: n, gpus: make([]string, n.Capacity.GPU), tasks: map[string]*Task{}}
		s.Nodes = append(s.Nodes, ni)
		s.byName[n.Name] = ni
	}
	return s
}

// Node returns the named node, or nil.
func (s *Snapshot) Node(name string) *NodeInfo { return s.byName[name] }

// Task returns a placed task by ID, or nil.
func (s *Snapshot) Task(id string) *Task { return s.tasks[id] }

// Placement returns where a task is placed.
func (s *Snapshot) Placement(taskID string) (Placement, bool) {
	p, ok := s.placements[taskID]
	return p, ok
}

// TotalCapacity sums capacity over all nodes.
func (s *Snapshot) TotalCapacity() Resources {
	var r Resources
	for _, n := range s.Nodes {
		r = r.Add(n.Node.Capacity)
	}
	return r
}

// Assign places t on the named node, taking the lowest-numbered free GPUs. It
// fails if t does not fit: use it when deciding where pods go.
func (s *Snapshot) Assign(t *Task, node string) error { return s.place(t, node, true) }

// Record notes that t is already running on the named node, without checking that
// it fits: use it when reading a real cluster, where pods are wherever they are
// (system pods, other schedulers' pods, overcommitted CPU). GPUs beyond the node's
// count are still counted in Used, so the node simply shows as full.
func (s *Snapshot) Record(t *Task, node string) error { return s.place(t, node, false) }

func (s *Snapshot) place(t *Task, node string, check bool) error {
	n := s.byName[node]
	if n == nil {
		return fmt.Errorf("assign %s: unknown node %q", t.ID, node)
	}
	if _, dup := s.placements[t.ID]; dup {
		return fmt.Errorf("assign %s: already placed", t.ID)
	}
	if ok, reason := CheckFit(n, t); check && !ok {
		return fmt.Errorf("assign %s to %s: %s", t.ID, node, reason)
	}
	devs := make([]int, 0, t.Request.GPU)
	for i, owner := range n.gpus {
		if int64(len(devs)) == t.Request.GPU {
			break
		}
		if owner == "" {
			devs = append(devs, i)
		}
	}
	for _, i := range devs {
		n.gpus[i] = t.ID
	}
	n.Used = n.Used.Add(t.Request)
	n.tasks[t.ID] = t
	s.tasks[t.ID] = t
	s.placements[t.ID] = Placement{Node: node, GPUs: devs}
	return nil
}

// Remove frees a placed task's resources.
func (s *Snapshot) Remove(taskID string) error {
	p, ok := s.placements[taskID]
	if !ok {
		return fmt.Errorf("remove %s: not placed", taskID)
	}
	n := s.byName[p.Node]
	t := s.tasks[taskID]
	for _, i := range p.GPUs {
		n.gpus[i] = ""
	}
	n.Used = n.Used.Sub(t.Request)
	delete(n.tasks, taskID)
	delete(s.tasks, taskID)
	delete(s.placements, taskID)
	return nil
}

// Clone returns an independent copy. Tasks and Nodes are shared because they are immutable.
func (s *Snapshot) Clone() *Snapshot {
	c := &Snapshot{
		Now:        s.Now,
		Nodes:      make([]*NodeInfo, len(s.Nodes)),
		byName:     make(map[string]*NodeInfo, len(s.Nodes)),
		placements: make(map[string]Placement, len(s.placements)),
		tasks:      maps.Clone(s.tasks),
	}
	for i, n := range s.Nodes {
		c.Nodes[i] = n.clone()
		c.byName[n.Node.Name] = c.Nodes[i]
	}
	for id, p := range s.placements {
		c.placements[id] = Placement{Node: p.Node, GPUs: slices.Clone(p.GPUs)}
	}
	return c
}

// compareStrings orders two strings, for sorting.
func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
