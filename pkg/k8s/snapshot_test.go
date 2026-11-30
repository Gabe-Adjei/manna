package k8s

// Tests for translating Kubernetes nodes and pods into the scheduler's types.

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// dgxNode is a node shaped like the kind cluster's workers: 8 GPUs and a rack label.
func dgxNode(name, rack string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{RackLabel: rack, GPUModelLabel: "H100-SXM"}},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
			GPUResource:           resource.MustParse("8"),
			corev1.ResourceCPU:    resource.MustParse("16"),
			corev1.ResourceMemory: resource.MustParse("64Gi"),
		}},
	}
}

// gpuPod is a pod asking for gpus GPUs, bound to node if node is not empty.
func gpuPod(ns, name, node string, gpus string, created int64) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(time.Unix(created, 0))},
		Spec: corev1.PodSpec{
			NodeName: node,
			Containers: []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				GPUResource:           resource.MustParse(gpus),
				corev1.ResourceCPU:    resource.MustParse("500m"),
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			}}}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func TestNodeFrom(t *testing.T) {
	n := NodeFrom(dgxNode("worker1", "rack-a"))
	want := core.Resources{GPU: 8, MilliCPU: 16000, MemoryMB: 64 * 1024}
	if n.Rack != "rack-a" || n.GPUModel != "H100-SXM" || n.NVLinkDomain != "worker1" || n.Capacity != want || n.Unschedulable {
		t.Errorf("node = %+v", n)
	}

	cp := dgxNode("control-plane", "")
	cp.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
	if !NodeFrom(cp).Unschedulable {
		t.Error("a NoSchedule-tainted node should take no new pods")
	}
}

func TestTaskFrom(t *testing.T) {
	p := gpuPod("team-a", "train-0", "", "8", 100)
	p.Labels = map[string]string{GangLabel: "train"}
	prio := int32(50)
	p.Spec.Priority = &prio
	tk := TaskFrom(p, 7)
	want := core.Task{ID: "team-a/train-0", Job: "team-a/train", Queue: "team-a", Priority: 50,
		Request: core.Resources{GPU: 8, MilliCPU: 500, MemoryMB: 1024}, Created: 100, Seq: 7}
	if tk.ID != want.ID || tk.Job != want.Job || tk.Queue != want.Queue || tk.Priority != want.Priority ||
		tk.Request != want.Request || tk.Created != want.Created || tk.Seq != want.Seq {
		t.Errorf("task = %+v, want %+v", *tk, want)
	}
	if solo := TaskFrom(gpuPod("team-a", "solo", "", "1", 0), 0); solo.Job != "team-a/solo" {
		t.Errorf("a pod without a gang label is its own job, got %q", solo.Job)
	}
}

func TestPodRequestCountsInitContainersLikeKubernetes(t *testing.T) {
	p := gpuPod("ns", "p", "", "2", 0)
	p.Spec.Containers = append(p.Spec.Containers, p.Spec.Containers[0]) // two containers: 4 GPUs, 1000m
	p.Spec.InitContainers = []corev1.Container{{Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("3"), // bigger than the containers' sum
	}}}}
	if got := PodRequest(p); got.GPU != 4 || got.MilliCPU != 3000 {
		t.Errorf("request = %+v, want 4 GPUs and 3000m CPU", got)
	}
}

// Running pods count, whoever scheduled them; pending and finished pods do not.
func TestBuildSnapshot(t *testing.T) {
	nodes := []*corev1.Node{dgxNode("w2", "rack-a"), dgxNode("w1", "rack-a")}
	done := gpuPod("ns", "done", "w1", "8", 0)
	done.Status.Phase = corev1.PodSucceeded
	pods := []*corev1.Pod{
		gpuPod("ns", "running", "w1", "4", 0),
		gpuPod("ns", "pending", "", "8", 0),
		done,
		gpuPod("ns", "lost", "gone", "1", 0), // on a node we do not know
	}
	s, errs := BuildSnapshot(nodes, pods)
	if len(s.Nodes) != 2 || s.Nodes[0].Node.Name != "w1" {
		t.Fatalf("nodes = %v, want w1, w2 in name order", s.Nodes)
	}
	if used := s.Node("w1").Used.GPU; used != 4 {
		t.Errorf("w1 uses %d GPUs, want 4 (only the running pod)", used)
	}
	if len(errs) != 1 {
		t.Errorf("errors = %v, want one for the pod on an unknown node", errs)
	}
}

// Observed pods are recorded even when they overcommit a node: the snapshot must
// describe the cluster as it is.
func TestBuildSnapshotRecordsOvercommittedNodes(t *testing.T) {
	s, errs := BuildSnapshot([]*corev1.Node{dgxNode("w1", "rack-a")},
		[]*corev1.Pod{gpuPod("ns", "a", "w1", "6", 0), gpuPod("ns", "b", "w1", "6", 1)})
	if len(errs) != 0 || s.Node("w1").Used.GPU != 12 || s.Node("w1").Free().GPU > 0 {
		t.Errorf("errs %v, used %d; want both pods recorded and the node full", errs, s.Node("w1").Used.GPU)
	}
}
