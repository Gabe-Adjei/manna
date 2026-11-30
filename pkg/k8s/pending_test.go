package k8s

// Tests for finding the pods this scheduler should place and grouping them into gangs.

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ours is a waiting pod for gpu-scheduler, in gang if gang is not empty, wanting
// minMembers pods in its gang if that is not empty.
func ours(name, gang, minMembers string, created int64) *corev1.Pod {
	p := gpuPod("team-a", name, "", "8", created)
	p.Spec.SchedulerName = "gpu-scheduler"
	p.Status.Phase = corev1.PodPending
	if gang != "" {
		p.Labels = map[string]string{GangLabel: gang}
	}
	if minMembers != "" {
		p.Annotations = map[string]string{GangMinMemberAnn: minMembers}
	}
	return p
}

func TestFindWorkGroupsGangs(t *testing.T) {
	pods := []*corev1.Pod{
		ours("train-0", "train", "2", 10),
		ours("train-1", "train", "2", 11),
		ours("solo", "", "", 12),
	}
	w := FindWork(pods, "gpu-scheduler")
	if len(w.Pending) != 3 || len(w.Jobs) != 2 || len(w.Incomplete) != 0 {
		t.Fatalf("work = %+v, want 3 pods in 2 jobs", w)
	}
	j := w.Jobs["team-a/train"]
	if j == nil || len(j.Tasks) != 2 || j.MinMember != 2 || j.Queue != "team-a" || j.Created != 10 {
		t.Errorf("train job = %+v", j)
	}
	if w.Jobs["team-a/solo"].MinMember != 1 {
		t.Errorf("solo job = %+v, want a gang of one", w.Jobs["team-a/solo"])
	}
}

// Only pods that asked for us, are not placed, and are not being deleted are ours.
func TestFindWorkIgnoresOtherPods(t *testing.T) {
	other := ours("other", "", "", 0)
	other.Spec.SchedulerName = "default-scheduler"
	placed := ours("placed", "", "", 0)
	placed.Spec.NodeName = "w1"
	placed.Status.Phase = corev1.PodRunning
	deleting := ours("deleting", "", "", 0)
	now := metav1.NewTime(time.Now())
	deleting.DeletionTimestamp = &now
	if w := FindWork([]*corev1.Pod{other, placed, deleting}, "gpu-scheduler"); len(w.Pending) != 0 {
		t.Errorf("pending = %v, want none", w.Pending)
	}
}

// A gang whose pods are still being created waits: placing 3 of 4 would strand GPUs.
func TestFindWorkWaitsForTheWholeGang(t *testing.T) {
	pods := []*corev1.Pod{ours("t-0", "t", "4", 0), ours("t-1", "t", "4", 0), ours("t-2", "t", "4", 0)}
	w := FindWork(pods, "gpu-scheduler")
	if len(w.Pending) != 0 || len(w.Incomplete) != 3 {
		t.Fatalf("work = %+v, want all 3 pods held back", w)
	}
	if r := w.Incomplete["team-a/t-0"]; !strings.Contains(r, "has 3 of its 4 pods") {
		t.Errorf("reason = %q", r)
	}
	pods = append(pods, ours("t-3", "t", "4", 0))
	if w := FindWork(pods, "gpu-scheduler"); len(w.Pending) != 4 {
		t.Errorf("with all 4 pods, pending = %d, want 4", len(w.Pending))
	}
}

// A gang with some pods already running counts them: the replacement for a lost pod
// is scheduled, and the job knows all of its members.
func TestFindWorkCountsRunningGangMembers(t *testing.T) {
	running := ours("t-0", "t", "2", 0)
	running.Spec.NodeName = "w1"
	running.Status.Phase = corev1.PodRunning
	w := FindWork([]*corev1.Pod{running, ours("t-1", "t", "2", 1)}, "gpu-scheduler")
	if len(w.Pending) != 1 || w.Pending[0].ID != "team-a/t-1" || len(w.Jobs["team-a/t"].Tasks) != 2 {
		t.Errorf("work = %+v, want the one waiting pod, in a job of 2", w)
	}
}
