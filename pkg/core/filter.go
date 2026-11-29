package core

// Filters decide whether a pod can run on a node at all: enough free GPUs, CPU and
// memory, a matching node selector, and a node that accepts new work.

import (
	"fmt"
	"slices"
	"strings"
)

// Reasons mirror kube-scheduler's wording so pending messages read the same.
const (
	ReasonUnschedulable = "node(s) were unschedulable"
	ReasonSelector      = "node(s) didn't match Pod's node affinity/selector"
	ReasonGPU           = "Insufficient nvidia.com/gpu"
	ReasonCPU           = "Insufficient cpu"
	ReasonMemory        = "Insufficient memory"
)

// MatchesNode checks constraints that no amount of preemption can fix.
func MatchesNode(n *NodeInfo, t *Task) (bool, string) {
	if n.Node.Unschedulable {
		return false, ReasonUnschedulable
	}
	for k, v := range t.NodeSelector {
		if n.Node.Labels[k] != v {
			return false, ReasonSelector
		}
	}
	return true, ""
}

// ResourcesFit checks whether req fits in free, naming the first short resource.
func ResourcesFit(free, req Resources) (bool, string) {
	switch {
	case req.GPU > free.GPU:
		return false, ReasonGPU
	case req.MilliCPU > free.MilliCPU:
		return false, ReasonCPU
	case req.MemoryMB > free.MemoryMB:
		return false, ReasonMemory
	}
	return true, ""
}

// CheckFit runs every filter for t on n.
func CheckFit(n *NodeInfo, t *Task) (bool, string) {
	if ok, reason := MatchesNode(n, t); !ok {
		return false, reason
	}
	return ResourcesFit(n.Free(), t.Request)
}

// SummarizeReasons formats per-node failures like kube-scheduler's FailedScheduling event:
// "0/4 nodes are available: 3 Insufficient nvidia.com/gpu, 1 node(s) were unschedulable."
func SummarizeReasons(totalNodes int, counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%d %s", counts[k], k)
	}
	return fmt.Sprintf("0/%d nodes are available: %s.", totalNodes, strings.Join(parts, ", "))
}
