// Package k8s connects the scheduler to a real Kubernetes cluster. It translates
// Kubernetes nodes and pods into the plain types in pkg/core, and turns the
// scheduler's decisions back into Kubernetes actions. It is the only package that
// imports Kubernetes libraries, so the scheduling logic stays the same code that
// runs in the simulator and the browser.
package k8s

// Reading the cluster: Kubernetes nodes and pods become a core.Snapshot.

import (
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// Labels and resource names the scheduler reads. hack/fake-gpus.sh sets the node
// labels on the kind cluster; on real GPU nodes they come from your node setup.
const (
	GPUResource      corev1.ResourceName = "nvidia.com/gpu"
	RackLabel                            = "topology.gpu-scheduler.io/rack"
	NVLinkLabel                          = "topology.gpu-scheduler.io/nvlink-domain"
	GPUModelLabel                        = "node.gpu-scheduler.io/gpu-model"
	GangLabel                            = "gpu-scheduler.io/gang-name"
	GangMinMemberAnn                     = "gpu-scheduler.io/gang-min-members"
	// SkippedAnn on a waiting pod saves its gang's starvation tally, so it survives
	// a scheduler restart or a change of leader.
	SkippedAnn = "gpu-scheduler.io/skipped-gpus"
)

// NodeFrom translates a Kubernetes node. Its capacity is what pods may use
// (allocatable). A node marked unschedulable, or with a NoSchedule or NoExecute
// taint, takes no new pods; tolerations are not modeled yet.
func NodeFrom(n *corev1.Node) *core.Node {
	unschedulable := n.Spec.Unschedulable
	for _, t := range n.Spec.Taints {
		if t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute {
			unschedulable = true
		}
	}
	domain := n.Labels[NVLinkLabel]
	if domain == "" {
		domain = n.Name // GPUs in one machine share NVLink
	}
	return &core.Node{
		Name:          n.Name,
		Rack:          n.Labels[RackLabel],
		NVLinkDomain:  domain,
		GPUModel:      n.Labels[GPUModelLabel],
		Labels:        n.Labels,
		Capacity:      resources(n.Status.Allocatable),
		Unschedulable: unschedulable,
	}
}

// PodRequest is what a pod asks for: the sum of its containers' requests, or the
// largest init container's if that is bigger, as Kubernetes counts it.
func PodRequest(p *corev1.Pod) core.Resources {
	var sum core.Resources
	for _, c := range p.Spec.Containers {
		sum = sum.Add(resources(c.Resources.Requests))
	}
	for _, c := range p.Spec.InitContainers {
		r := resources(c.Resources.Requests)
		sum = core.Resources{GPU: max(sum.GPU, r.GPU), MilliCPU: max(sum.MilliCPU, r.MilliCPU), MemoryMB: max(sum.MemoryMB, r.MemoryMB)}
	}
	return sum
}

// TaskFrom translates a pod. Its job is the gang named by the gang label, or the pod
// alone; its team is its namespace. seq breaks ties between pods created in the
// same second. A pod being deleted is marked Leaving: it still holds its node's
// resources until it is gone.
func TaskFrom(p *corev1.Pod, seq int64) *core.Task {
	var prio int32
	if p.Spec.Priority != nil {
		prio = *p.Spec.Priority
	}
	return &core.Task{
		ID:           PodKey(p),
		Job:          JobKey(p),
		Queue:        p.Namespace,
		Priority:     prio,
		Request:      PodRequest(p),
		NodeSelector: p.Spec.NodeSelector,
		Created:      p.CreationTimestamp.Unix(),
		Seq:          seq,
		Leaving:      p.DeletionTimestamp != nil,
	}
}

// PodKey is a pod's ID in the scheduler: namespace/name.
func PodKey(p *corev1.Pod) string { return p.Namespace + "/" + p.Name }

// JobKey is the job a pod belongs to: namespace/gang-name, or the pod itself.
func JobKey(p *corev1.Pod) string {
	if g := p.Labels[GangLabel]; g != "" {
		return p.Namespace + "/" + g
	}
	return PodKey(p)
}

// Holds reports whether a pod holds resources on its node: it is bound and has
// not finished.
func Holds(p *corev1.Pod) bool {
	return p.Spec.NodeName != "" && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed
}

// BuildSnapshot is the cluster as the scheduler sees it: every node, and every pod
// holding resources on one, whoever scheduled it. Pods on nodes it does not know
// are skipped and reported.
func BuildSnapshot(nodes []*corev1.Node, pods []*corev1.Pod) (*core.Snapshot, []error) {
	cn := make([]*core.Node, 0, len(nodes))
	for _, n := range nodes {
		cn = append(cn, NodeFrom(n))
	}
	slices.SortFunc(cn, func(a, b *core.Node) int { return strings.Compare(a.Name, b.Name) })
	s := core.NewSnapshot(cn)

	var errs []error
	for i, p := range ordered(pods) {
		if !Holds(p) {
			continue
		}
		if err := s.Record(TaskFrom(p, int64(i)), p.Spec.NodeName); err != nil {
			errs = append(errs, fmt.Errorf("pod %s: %w", PodKey(p), err))
		}
	}
	return s, errs
}

// ordered sorts pods by creation time, then namespace/name, so task sequence
// numbers are stable from one cycle to the next.
func ordered(pods []*corev1.Pod) []*corev1.Pod {
	out := slices.Clone(pods)
	slices.SortStableFunc(out, func(a, b *corev1.Pod) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(PodKey(a), PodKey(b))
	})
	return out
}

// resources reads GPUs, CPU (in millicores) and memory (in MiB) from a resource list.
func resources(l corev1.ResourceList) core.Resources {
	get := func(name corev1.ResourceName) resource.Quantity { return l[name] }
	cpu, mem, gpu := get(corev1.ResourceCPU), get(corev1.ResourceMemory), get(GPUResource)
	return core.Resources{GPU: gpu.Value(), MilliCPU: cpu.MilliValue(), MemoryMB: mem.Value() / (1 << 20)}
}
