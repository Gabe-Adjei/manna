package sim

// Workloads to replay: the cluster shape, hand-built scenarios that each expose one
// failure of the default scheduler, and a random mixed workload at a chosen load.

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"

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
	// InterleavedPods creates same-tick arrivals' pods alternately (see
	// Engine.SetInterleavedPods). Off means each job's pods are created together.
	InterleavedPods bool `json:"interleavedPods,omitempty"`
}

// job is shorthand for a JobSpec with pods identical pods of gpusPerPod GPUs each.
func job(id, queue string, arrival int64, pods int, gpusPerPod, duration int64) JobSpec {
	return JobSpec{ID: id, Queue: queue, Arrival: arrival, Pods: pods, PerPod: PerGPU(gpusPerPod), Duration: duration}
}

// Scenarios returns the built-in demos, each built to expose one failure of the default scheduler.
func Scenarios() []Scenario {
	return []Scenario{
		{
			Name:  "deadlock",
			Title: "Two training jobs, one deadlock",
			Description: "Two 24-GPU jobs arrive together on a 32-GPU cluster, their pods created " +
				"alternately, as a training operator or several users creating pods at once would. " +
				"Each job grabs half the nodes and neither can ever finish placing. (With plain " +
				"Kubernetes Jobs, which create one job's pods after the other's, one job runs instead.)",
			InterleavedPods: true,
			Nodes:           DGXCluster(2, 2),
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
		{
			Name:  "noisy-neighbor",
			Title: "One team floods the cluster",
			Description: "Two teams share the cluster, each promised half. Team B submits 16 big batch " +
				"jobs at once; team A's small jobs, arriving every 15 ticks, queue behind all of them " +
				"even though team A is using nothing.",
			Nodes: DGXCluster(2, 2),
			Jobs: func() []JobSpec {
				var js []JobSpec
				for i := range 16 {
					js = append(js, job(fmt.Sprintf("batch-%02d", i+1), "team-b", 0, 1, 8, 100))
				}
				for i := range 8 {
					js = append(js, job(fmt.Sprintf("dev-%02d", i+1), "team-a", int64(5+15*i), 1, 8, 20))
				}
				return js
			}(),
		},
		{
			Name:  "urgent",
			Title: "An urgent job arrives",
			Description: "Two low-priority 2-node batch jobs fill the cluster for 400 ticks. At tick 10 a " +
				"high-priority 2-node job arrives that needs only 20 ticks.",
			Nodes: DGXCluster(2, 2),
			Jobs: []JobSpec{
				withPriority(job("batch-a", "team-a", 0, 2, 8, 400), 0),
				withPriority(job("batch-b", "team-a", 0, 2, 8, 400), 0),
				withPriority(job("urgent", "team-a", 10, 2, 8, 20), 100),
			},
		},
		{
			Name:  "reclaim",
			Title: "Taking back borrowed GPUs",
			Description: "Team B borrows the whole cluster with four long jobs while team A is idle. At " +
				"tick 10 team A submits a 2-node job and is owed half the cluster.",
			Nodes: DGXCluster(2, 2),
			Jobs: func() []JobSpec {
				var js []JobSpec
				for i := range 4 {
					js = append(js, job(fmt.Sprintf("long-%d", i+1), "team-b", 0, 1, 8, 300))
				}
				return append(js, job("train", "team-a", 10, 2, 8, 40))
			}(),
		},
		Mixed(1, 60),
	}
}

// withPriority returns js with its priority set; higher runs first.
func withPriority(js JobSpec, p int32) JobSpec {
	js.Priority = p
	return js
}

// jobClass is one kind of job in the mixed workload.
type jobClass struct {
	share       float64 // fraction of jobs
	pods        int
	gpusPerPod  []int64 // chosen uniformly
	minDuration int64   // duration is uniform in [minDuration, maxDuration]
	maxDuration int64
}

// mix is the mixed workload: mostly small inference and fine-tuning jobs, with
// occasional large multi-node training runs. Shares must add up to 1.
var mix = []jobClass{
	{share: 0.45, pods: 1, gpusPerPod: []int64{1, 2, 4}, minDuration: 10, maxDuration: 60}, // inference
	{share: 0.30, pods: 1, gpusPerPod: []int64{8}, minDuration: 20, maxDuration: 80},       // single-node fine-tune
	{share: 0.15, pods: 2, gpusPerPod: []int64{8}, minDuration: 30, maxDuration: 120},      // 2-node training
	{share: 0.10, pods: 4, gpusPerPod: []int64{8}, minDuration: 40, maxDuration: 150},      // 4-node training
}

// meanJobWork is the expected GPU-ticks of one job drawn from mix.
func meanJobWork() float64 {
	var w float64
	for _, c := range mix {
		var gpus float64
		for _, g := range c.gpusPerPod {
			gpus += float64(g)
		}
		gpus /= float64(len(c.gpusPerPod))
		w += c.share * float64(c.pods) * gpus * float64(c.minDuration+c.maxDuration) / 2
	}
	return w
}

// DefaultLoad is how busy the mixed workload keeps the cluster on average.
// Real GPU clusters are planned to run at roughly 70-90% of capacity.
const DefaultLoad = 0.85

// Mixed is MixedAtLoad at DefaultLoad.
func Mixed(seed uint64, n int) Scenario { return MixedAtLoad(seed, n, DefaultLoad) }

// MixedAtLoad generates n jobs from mix, reproducibly for a given seed. Arrivals
// are spaced so the cluster is asked for `load` of its capacity on average: at
// 1.0 the work arriving exactly matches what the GPUs can do, and above 1.0 the
// queue grows without bound until arrivals stop.
func MixedAtLoad(seed uint64, n int, load float64) Scenario {
	nodes := DGXCluster(2, 2)
	var capacity float64
	for _, nd := range nodes {
		capacity += float64(nd.Capacity.GPU)
	}
	meanGap := meanJobWork() / (load * capacity)

	rng := rand.New(rand.NewPCG(seed, 0x6d697865))
	var jobs []JobSpec
	var t float64
	for i := range n {
		t += -math.Log(1-rng.Float64()) * meanGap // Poisson arrivals
		c := pickClass(rng.Float64())
		js := job(fmt.Sprintf("job-%03d", i+1), []string{"team-a", "team-b"}[rng.IntN(2)], int64(t), c.pods,
			c.gpusPerPod[rng.IntN(len(c.gpusPerPod))], c.minDuration+rng.Int64N(c.maxDuration-c.minDuration+1))
		jobs = append(jobs, js)
	}
	return Scenario{
		Name:  "mixed",
		Title: "Realistic mixed workload",
		Description: fmt.Sprintf("%d jobs from two teams: inference, single-node fine-tunes and multi-node "+
			"training, arriving at random so the cluster is %.0f%% loaded on average (seed %d).", n, 100*load, seed),
		Nodes: nodes,
		Jobs:  jobs,
	}
}

// pickClass maps a random number in [0, 1) to a job class according to the shares in mix.
// Priorities MarkPriorities gives jobs; jobs it leaves alone keep priority 0.
const (
	UrgentPriority = 100
	LowPriority    = -100
)

// MarkPriorities returns sc with about urgent of its jobs made urgent and about low
// of them made low priority (background work), chosen at random from seed. It uses
// its own random numbers, so the jobs themselves are exactly those of the unmarked
// workload.
func MarkPriorities(sc Scenario, seed uint64, urgent, low float64) Scenario {
	rng := rand.New(rand.NewPCG(seed, 0x75726765))
	jobs := slices.Clone(sc.Jobs)
	for i := range jobs {
		switch p := rng.Float64(); {
		case p < urgent:
			jobs[i].Priority = UrgentPriority
		case p < urgent+low:
			jobs[i].Priority = LowPriority
		}
	}
	sc.Jobs = jobs
	sc.Description += fmt.Sprintf(" About %.0f%% of jobs are urgent and %.0f%% low priority.", 100*urgent, 100*low)
	return sc
}

func pickClass(p float64) jobClass {
	for _, c := range mix {
		if p < c.share {
			return c
		}
		p -= c.share
	}
	return mix[len(mix)-1]
}
