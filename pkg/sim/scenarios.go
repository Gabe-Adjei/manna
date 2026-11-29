package sim

import (
	"fmt"
	"math"
	"math/rand/v2"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// DGX H100 node shape: 8 GPUs, 2x56-core CPUs, 2 TB RAM.
const (
	GPUsPerNode = 8
	nodeCPU     = 112_000
	nodeMemMB   = 2_000_000
)

// PerGPU is a pod request with CPU and memory proportional to n GPUs, like a real training pod.
func PerGPU(n int64) core.Resources {
	return core.Resources{GPU: n, MilliCPU: 12_000 * n, MemoryMB: 200_000 * n}
}

// DGXCluster builds racks of 8-GPU nodes named dgx-a1, dgx-a2, dgx-b1, ...
func DGXCluster(racks, nodesPerRack int) []*core.Node {
	var nodes []*core.Node
	for r := range racks {
		rack := fmt.Sprintf("rack-%c", 'a'+r)
		for i := range nodesPerRack {
			name := fmt.Sprintf("dgx-%c%d", 'a'+r, i+1)
			nodes = append(nodes, &core.Node{
				Name: name, Rack: rack, NVLinkDomain: name, GPUModel: "H100-SXM",
				Labels:   map[string]string{"topology.gpu-scheduler.io/rack": rack, "node.gpu-scheduler.io/gpu-model": "H100-SXM"},
				Capacity: core.Resources{GPU: GPUsPerNode, MilliCPU: nodeCPU, MemoryMB: nodeMemMB},
			})
		}
	}
	return nodes
}

// Scenario is a named workload on a named cluster.
type Scenario struct {
	Name        string       `json:"name"`
	Title       string       `json:"title"`
	Description string       `json:"description"`
	Nodes       []*core.Node `json:"-"`
	Jobs        []JobSpec    `json:"jobs"`
}

func job(id, queue string, arrival int64, pods int, gpusPerPod, duration int64) JobSpec {
	return JobSpec{ID: id, Queue: queue, Arrival: arrival, Pods: pods, PerPod: PerGPU(gpusPerPod), Duration: duration}
}

// Scenarios returns the built-in demos, each built to expose one failure of the default scheduler.
func Scenarios() []Scenario {
	return []Scenario{
		{
			Name:  "deadlock",
			Title: "Two training jobs, one deadlock",
			Description: "Two 24-GPU jobs arrive together on a 32-GPU cluster. Their pods are created " +
				"interleaved, each job grabs half the nodes, and neither can ever finish placing.",
			Nodes: DGXCluster(2, 2),
			Jobs: []JobSpec{
				job("train-a", "team-a", 0, 3, 8, 20),
				job("train-b", "team-b", 0, 3, 8, 20),
			},
		},
		{
			Name:  "stranding",
			Title: "Half-placed job holds GPUs hostage",
			Description: "A 32-GPU job arrives while one node is busy. Three of its pods bind and hold " +
				"24 GPUs doing nothing, which blocks a 16-GPU job that would have fit.",
			Nodes: DGXCluster(2, 2),
			Jobs: []JobSpec{
				job("finetune", "team-a", 0, 1, 8, 30),
				job("pretrain", "team-b", 1, 4, 8, 40),
				job("sweep", "team-a", 2, 2, 8, 10),
			},
		},
		{
			Name:  "fragmentation",
			Title: "Inference spreads, training starves",
			Description: "Twelve 1-GPU inference pods spread evenly over every node. A 16-GPU training " +
				"job then finds no node with 8 free GPUs, although 20 GPUs are free in total.",
			Nodes: DGXCluster(2, 2),
			Jobs: func() []JobSpec {
				var js []JobSpec
				for i := range 12 {
					js = append(js, job(fmt.Sprintf("infer-%02d", i+1), "team-b", 0, 1, 1, 60))
				}
				return append(js, job("train", "team-a", 5, 2, 8, 20))
			}(),
		},
		Mixed(1, 60),
	}
}

// Mixed generates a reproducible realistic mix: mostly small inference and
// fine-tuning jobs with occasional large multi-node training runs.
func Mixed(seed uint64, n int) Scenario {
	rng := rand.New(rand.NewPCG(seed, 0x6d697865))
	var jobs []JobSpec
	var t float64
	between := func(lo, hi int64) int64 { return lo + rng.Int64N(hi-lo+1) }
	for i := range n {
		t += -math.Log(1-rng.Float64()) * 3 // Poisson arrivals, mean gap 3 ticks
		queue := []string{"team-a", "team-b"}[rng.IntN(2)]
		var js JobSpec
		switch p := rng.Float64(); {
		case p < 0.45:
			js = job("", queue, 0, 1, []int64{1, 2, 4}[rng.IntN(3)], between(10, 60))
		case p < 0.75:
			js = job("", queue, 0, 1, 8, between(20, 80))
		case p < 0.90:
			js = job("", queue, 0, 2, 8, between(30, 120))
		default:
			js = job("", queue, 0, 4, 8, between(40, 150))
		}
		js.ID = fmt.Sprintf("job-%03d", i+1)
		js.Arrival = int64(t)
		jobs = append(jobs, js)
	}
	return Scenario{
		Name:  "mixed",
		Title: "Realistic mixed workload",
		Description: fmt.Sprintf("%d jobs from two teams: inference, single-node fine-tunes and "+
			"multi-node training, with random arrivals (seed %d).", n, seed),
		Nodes: DGXCluster(2, 2),
		Jobs:  jobs,
	}
}
