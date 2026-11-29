// Package baseline models the default kube-scheduler so gpu-scheduler can be
// compared against what Kubernetes actually does today, not a strawman.
//
// Modeled from the default scheduler profile:
//   - Queue order: PrioritySort (priority desc, then creation time).
//   - One pod per cycle: no notion of jobs or gangs.
//   - Filter: NodeResourcesFit, NodeAffinity (nodeSelector), NodeUnschedulable.
//   - Score: NodeResourcesFit/LeastAllocated + NodeResourcesBalancedAllocation,
//     both over cpu and memory only, weight 1 each. Extended resources such as
//     nvidia.com/gpu are not scored by default, so GPUs are placed blind.
//   - Zero requests count as 100m CPU / 200Mi memory when scoring (non-zero defaults).
//   - Ties between equal top scores are broken at random.
//   - DefaultPreemption: evict the fewest, least important lower-priority pods on
//     one node; the preemptor is nominated there and waits for the next cycle.
//
// Omitted because the GPU workloads here don't use them: PodDisruptionBudgets,
// inter-pod affinity, taints/tolerations, PodTopologySpread, image locality.
package baseline

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

const (
	defaultMilliCPURequest = 100 // kube-scheduler's DefaultMilliCPURequest
	defaultMemoryMBRequest = 200 // kube-scheduler's DefaultMemoryRequest (200Mi)
	maxNodeScore           = 100
)

// KubeDefault is the baseline policy.
type KubeDefault struct {
	rng *rand.Rand
}

// NewKubeDefault returns the baseline with a seeded tie-breaker for reproducible runs.
func NewKubeDefault(seed uint64) *KubeDefault {
	return &KubeDefault{rng: rand.New(rand.NewPCG(seed, 0x6b756265))}
}

// Name implements core.Policy.
func (*KubeDefault) Name() string { return "kube-default" }

// Schedule implements core.Policy.
func (k *KubeDefault) Schedule(snap *core.Snapshot, pending []*core.Task, _ map[string]*core.Job) core.Decision {
	s := snap.Clone()
	order := slices.Clone(pending)
	core.SortByPriority(order)

	d := core.Decision{Pending: map[string]string{}}
	for _, t := range order {
		feasible, reasons := filter(s, t)
		if len(feasible) > 0 {
			node := k.pick(t, feasible)
			if err := s.Assign(t, node.Node.Name); err != nil {
				panic(err) // filter said it fits; anything else is a bug
			}
			d.Bindings = append(d.Bindings, core.Binding{TaskID: t.ID, Node: node.Node.Name})
			continue
		}
		msg := core.SummarizeReasons(len(s.Nodes), reasons)
		if c, ok := preempt(s, t); ok {
			// Victims leave now; the preemptor is nominated to the node and holds the
			// space for this cycle so lower-priority pods cannot take it.
			for _, v := range c.victims {
				_ = s.Remove(v.ID)
				d.Evictions = append(d.Evictions, v.ID)
			}
			if err := s.Assign(t, c.node.Node.Name); err != nil {
				panic(err)
			}
			msg = fmt.Sprintf("%s Preempting %d pod(s) on %s.", msg, len(c.victims), c.node.Node.Name)
		}
		d.Pending[t.ID] = msg
	}
	return d
}

// filter returns the nodes where t fits, plus a count of reasons why the others
// did not ("Insufficient nvidia.com/gpu": 3), used for the pending message.
func filter(s *core.Snapshot, t *core.Task) ([]*core.NodeInfo, map[string]int) {
	var feasible []*core.NodeInfo
	reasons := map[string]int{}
	for _, n := range s.Nodes {
		if ok, reason := core.CheckFit(n, t); ok {
			feasible = append(feasible, n)
		} else {
			reasons[reason]++
		}
	}
	return feasible, reasons
}

// pick returns the highest-scoring node, choosing uniformly among ties
// (kube-scheduler's selectHost uses reservoir sampling for the same effect).
func (k *KubeDefault) pick(t *core.Task, nodes []*core.NodeInfo) *core.NodeInfo {
	var best *core.NodeInfo
	bestScore, ties := int64(-1), 0
	for _, n := range nodes {
		sc := score(n, t)
		switch {
		case sc > bestScore:
			best, bestScore, ties = n, sc, 1
		case sc == bestScore:
			ties++
			if k.rng.IntN(ties) == 0 {
				best = n
			}
		}
	}
	return best
}

// nonZero returns def when v is 0. kube-scheduler scores pods with no request as if
// they asked for a small default, so they still spread out.
func nonZero(v, def int64) int64 {
	if v == 0 {
		return def
	}
	return v
}

// score = LeastAllocated + BalancedAllocation, each 0..100, over cpu and memory.
func score(n *core.NodeInfo, t *core.Task) int64 {
	capCPU, capMem := n.Node.Capacity.MilliCPU, n.Node.Capacity.MemoryMB
	if capCPU == 0 || capMem == 0 {
		return 0
	}
	reqCPU := n.Used.MilliCPU + nonZero(t.Request.MilliCPU, defaultMilliCPURequest)
	reqMem := n.Used.MemoryMB + nonZero(t.Request.MemoryMB, defaultMemoryMBRequest)

	leastAllocated := func(req, capacity int64) int64 {
		if req > capacity {
			return 0
		}
		return (capacity - req) * maxNodeScore / capacity
	}
	least := (leastAllocated(reqCPU, capCPU) + leastAllocated(reqMem, capMem)) / 2

	fCPU := min(float64(reqCPU)/float64(capCPU), 1)
	fMem := min(float64(reqMem)/float64(capMem), 1)
	std := abs(fCPU-fMem) / 2 // population std-dev of two values
	balanced := int64((1 - std) * maxNodeScore)

	return least + balanced
}

// abs is the absolute value of f.
func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// candidate is a node where t could run if the listed lower-priority pods were evicted.
type candidate struct {
	node    *core.NodeInfo
	victims []*core.Task
}

// preempt finds the node where evicting lower-priority pods lets t fit at the lowest cost.
func preempt(s *core.Snapshot, t *core.Task) (candidate, bool) {
	var cands []candidate
	for _, n := range s.Nodes {
		if ok, _ := core.MatchesNode(n, t); !ok {
			continue // preemption cannot fix a selector mismatch
		}
		var lower []*core.Task
		free := n.Free()
		for _, r := range n.Tasks() {
			if r.Priority < t.Priority {
				lower = append(lower, r)
				free = free.Add(r.Request)
			}
		}
		if !t.Request.LessEqual(free) {
			continue
		}
		// Reprieve: try to keep the most important victims, evict the rest.
		slices.SortStableFunc(lower, func(a, b *core.Task) int {
			return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(a.Created, b.Created))
		})
		var victims []*core.Task
		for _, r := range lower {
			if t.Request.LessEqual(free.Sub(r.Request)) {
				free = free.Sub(r.Request) // keep r running
			} else {
				victims = append(victims, r)
			}
		}
		cands = append(cands, candidate{node: n, victims: victims})
	}
	if len(cands) == 0 {
		return candidate{}, false
	}
	// pickOneNodeForPreemption: lowest highest-victim priority, then lowest sum of
	// priorities, then fewest victims. Ties keep node order.
	best := slices.MinFunc(cands, func(a, b candidate) int {
		return cmp.Or(
			cmp.Compare(maxPriority(a.victims), maxPriority(b.victims)),
			cmp.Compare(sumPriority(a.victims), sumPriority(b.victims)),
			cmp.Compare(len(a.victims), len(b.victims)),
		)
	})
	return best, true
}

// maxPriority is the highest priority among ts, used to prefer evicting the least important pods.
func maxPriority(ts []*core.Task) int64 {
	m := int64(-1 << 32)
	for _, t := range ts {
		m = max(m, int64(t.Priority))
	}
	return m
}

// sumPriority adds up the priorities of ts, the second tie-breaker when choosing victims.
func sumPriority(ts []*core.Task) int64 {
	var sum int64
	for _, t := range ts {
		sum += int64(t.Priority) + (1 << 31) // shift so negative priorities still add up sensibly
	}
	return sum
}
