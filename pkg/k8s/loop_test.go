package k8s

// Tests for the scheduling loop against Kubernetes' fake client, which records the
// API calls instead of talking to a cluster.

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/record"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// runner returns a Runner over a fake cluster holding objs, and its event recorder.
func runner(objs ...runtime.Object) (*Runner, *fake.Clientset, *record.FakeRecorder) {
	c := fake.NewClientset(objs...)
	rec := record.NewFakeRecorder(100)
	return &Runner{
		Client: c, SchedulerName: "gpu-scheduler", Policy: core.NewScheduler(), Recorder: rec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return time.Unix(1000, 0) },
	}, c, rec
}

// bindings lists "pod->node" for every binding the fake client received.
func bindings(c *fake.Clientset) []string {
	var out []string
	for _, a := range c.Actions() {
		if ca, ok := a.(k8stesting.CreateAction); ok && a.GetSubresource() == "binding" {
			b := ca.GetObject().(*corev1.Binding)
			out = append(out, b.Name+"->"+b.Target.Name)
		}
	}
	return out
}

func drain(rec *record.FakeRecorder) []string {
	var out []string
	for {
		select {
		case e := <-rec.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

// The goal example: a 4x8 gang on four empty 8-GPU machines is bound in one cycle,
// one pod per machine, each with a Scheduled event.
func TestCycleBindsAWholeGang(t *testing.T) {
	objs := []runtime.Object{dgxNode("w1", "rack-a"), dgxNode("w2", "rack-a"), dgxNode("w3", "rack-b"), dgxNode("w4", "rack-b")}
	for _, n := range []string{"t-0", "t-1", "t-2", "t-3"} {
		objs = append(objs, ours(n, "t", "4", 0))
	}
	r, c, rec := runner(objs...)
	res, err := r.Cycle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := bindings(c)
	if res.Bound != 4 || len(got) != 4 {
		t.Fatalf("result %+v, bindings %v; want all 4 pods bound", res, got)
	}
	nodes := map[string]bool{}
	for _, b := range got {
		nodes[b[strings.Index(b, "->")+2:]] = true
	}
	if len(nodes) != 4 {
		t.Errorf("bindings %v, want one pod per machine", got)
	}
	if ev := drain(rec); len(ev) != 4 || !strings.HasPrefix(ev[0], "Normal Scheduled") {
		t.Errorf("events = %v, want 4 Scheduled events", ev)
	}
}

// A gang that does not fit is not bound at all, and each pod gets the reason once:
// a second cycle with the same reason posts nothing new.
func TestCycleExplainsWaitingPodsOnce(t *testing.T) {
	objs := []runtime.Object{dgxNode("w1", "rack-a")} // 8 GPUs; the gang needs 16
	objs = append(objs, ours("t-0", "t", "2", 0), ours("t-1", "t", "2", 0))
	r, c, rec := runner(objs...)
	for range 2 {
		if _, err := r.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := bindings(c); len(got) != 0 {
		t.Errorf("bindings %v, want none: the gang does not fit", got)
	}
	ev := drain(rec)
	if len(ev) != 2 || !strings.Contains(ev[0], "FailedScheduling") || !strings.Contains(ev[0], "must start together") {
		t.Errorf("events = %v, want one FailedScheduling event per pod, explaining the gang", ev)
	}
}

// A gang whose pods are not all created yet waits, and says so.
func TestCycleWaitsForAnIncompleteGang(t *testing.T) {
	r, c, rec := runner(dgxNode("w1", "rack-a"), dgxNode("w2", "rack-a"), ours("t-0", "t", "2", 0))
	if _, err := r.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := bindings(c); len(got) != 0 {
		t.Errorf("bindings %v, want none until both pods exist", got)
	}
	if ev := drain(rec); len(ev) != 1 || !strings.Contains(ev[0], "has 1 of its 2 pods") {
		t.Errorf("events = %v", ev)
	}
}

// evictions lists the pods the fake client was asked to evict.
func evictions(c *fake.Clientset) []string {
	var out []string
	for _, a := range c.Actions() {
		if ca, ok := a.(k8stesting.CreateAction); ok && a.GetSubresource() == "eviction" {
			out = append(out, ca.GetObject().(*policyv1.Eviction).Name)
		}
	}
	return out
}

// bound is a running pod of the given gang and priority on node.
func bound(name, gang, node string, prio int32) *corev1.Pod {
	p := ours(name, gang, "", 0)
	p.Spec.NodeName = node
	p.Status.Phase = corev1.PodRunning
	p.Spec.Priority = &prio
	return p
}

// The urgent story on a (fake) cluster: two low-priority 2x8 jobs fill it and an
// urgent 2x8 job arrives. One whole batch job is evicted through the eviction API,
// with a Preempted event on each of its pods; nothing is bound yet.
func TestCycleEvictsAWholeJobForAnUrgentOne(t *testing.T) {
	urgent0, urgent1 := ours("u-0", "u", "2", 10), ours("u-1", "u", "2", 10)
	prio := int32(100)
	urgent0.Spec.Priority, urgent1.Spec.Priority = &prio, &prio
	r, c, rec := runner(
		dgxNode("w1", "rack-a"), dgxNode("w2", "rack-a"), dgxNode("w3", "rack-b"), dgxNode("w4", "rack-b"),
		bound("a-0", "a", "w1", 0), bound("a-1", "a", "w2", 0),
		bound("b-0", "b", "w3", 0), bound("b-1", "b", "w4", 0),
		urgent0, urgent1,
	)
	res, err := r.Cycle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := evictions(c)
	if res.Evicted != 2 || len(got) != 2 || got[0][:2] != got[1][:2] {
		t.Fatalf("result %+v, evictions %v; want both pods of one batch job", res, got)
	}
	if len(bindings(c)) != 0 {
		t.Errorf("bindings %v; the urgent job should wait for the victims to leave", bindings(c))
	}
	preempted := 0
	for _, e := range drain(rec) {
		if strings.Contains(e, "Preempted") {
			preempted++
		}
	}
	if preempted != 2 {
		t.Errorf("%d Preempted events, want 2", preempted)
	}
}

// withGPUs sets how many GPUs pod p asks for.
func withGPUs(p *corev1.Pod, gpus string) *corev1.Pod {
	p.Spec.Containers[0].Resources.Requests[GPUResource] = resource.MustParse(gpus)
	return p
}

// patches lists "pod: patch" for every patch the fake client received.
func patches(c *fake.Clientset) []string {
	var out []string
	for _, a := range c.Actions() {
		if pa, ok := a.(k8stesting.PatchAction); ok {
			out = append(out, pa.GetName()+": "+string(pa.GetPatch()))
		}
	}
	return out
}

// Each machine has 1 GPU free, so the waiting 2x8 gang "big" cannot fit. A newer
// 1-GPU pod starts ahead of it, so big's starvation tally rises to 1, and the
// scheduler saves that on both of big's waiting pods.
func TestCycleSavesTheTallyOnWaitingPods(t *testing.T) {
	objs := []runtime.Object{dgxNode("w1", "rack-a"), dgxNode("w2", "rack-a"), dgxNode("w3", "rack-b"), dgxNode("w4", "rack-b")}
	for _, n := range []string{"w1", "w2", "w3", "w4"} {
		objs = append(objs, withGPUs(bound("old-"+n, "", n, 0), "7"))
	}
	objs = append(objs, ours("big-0", "big", "2", 10), ours("big-1", "big", "2", 10), withGPUs(ours("small", "", "", 20), "1"))
	r, c, _ := runner(objs...)
	if _, err := r.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := patches(c)
	want := `{"metadata":{"annotations":{"gpu-scheduler.io/skipped-gpus":"1"}}}`
	if len(got) != 2 || !strings.HasSuffix(got[0], want) || !strings.HasSuffix(got[1], want) {
		t.Errorf("patches = %v, want big-0 and big-1 annotated with a tally of 1", got)
	}
}

// A new leader starts with an empty tally. Big's pods carry the tally the old leader
// saved (16, its full size), so on its first cycle the new leader protects big right
// away, as the old one would have.
func TestNewLeaderRestoresTheTally(t *testing.T) {
	setup := func(saved string) []runtime.Object {
		objs := []runtime.Object{dgxNode("w1", "rack-a"), dgxNode("w2", "rack-a"), dgxNode("w3", "rack-b"), dgxNode("w4", "rack-b")}
		for _, n := range []string{"w1", "w2", "w3", "w4"} {
			objs = append(objs, withGPUs(bound("old-"+n, "", n, 0), "7"))
		}
		for _, n := range []string{"big-0", "big-1"} {
			p := ours(n, "big", "2", 10)
			if saved != "" {
				p.Annotations[SkippedAnn] = saved
			}
			objs = append(objs, p)
		}
		return objs
	}
	protected := func(objs []runtime.Object) bool {
		r, _, rec := runner(objs...)
		if _, err := r.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, e := range drain(rec) {
			if strings.Contains(e, "Protected:") {
				return true
			}
		}
		return false
	}
	if protected(setup("")) {
		t.Error("with no saved tally, big should not be protected yet")
	}
	if !protected(setup("16")) {
		t.Error("with a saved tally of 16, the new leader should protect big on its first cycle")
	}
}
