package core

// Policy is the interface every scheduler implements, plus the Decision it returns:
// which pods to bind where, which to evict, and why the rest are waiting.

import (
	"cmp"
	"slices"
)

// Binding assigns a pending task to a node.
type Binding struct {
	TaskID string `json:"taskID"`
	Node   string `json:"node"`
}

// Decision is the output of one scheduling cycle.
type Decision struct {
	Bindings []Binding `json:"bindings"`
	// Evictions are running task IDs to remove so higher-priority work can fit.
	Evictions []string `json:"evictions"`
	// Pending explains, per task left unplaced, why.
	Pending map[string]string `json:"pending"`
	// Held maps machines being saved for a protected gang to that gang's job ID.
	// Nothing new starts on them this cycle. Empty when no machines are held.
	Held map[string]string `json:"held,omitempty"`
}

// Policy is a scheduling algorithm. Schedule must not modify snap; it may Clone it.
type Policy interface {
	Name() string
	Schedule(snap *Snapshot, pending []*Task, jobs map[string]*Job) Decision
}

// SortByPriority orders tasks the way kube-scheduler's PrioritySort queue does:
// higher priority first, then older first, then creation order.
func SortByPriority(tasks []*Task) {
	slices.SortStableFunc(tasks, func(a, b *Task) int {
		return cmp.Or(
			cmp.Compare(b.Priority, a.Priority),
			cmp.Compare(a.Created, b.Created),
			cmp.Compare(a.Seq, b.Seq),
		)
	})
}
