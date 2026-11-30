package k8s

// The scheduling loop: read the cluster, run one cycle of the scheduler, and carry
// out its decision by binding pods and posting events.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
)

// Runner drives a core.Policy against a real cluster.
type Runner struct {
	Client        kubernetes.Interface
	SchedulerName string
	// Policy is kept from cycle to cycle, so it keeps its memory (the starvation
	// tally, nominated gangs) between cycles.
	Policy   core.Policy
	Recorder record.EventRecorder
	Log      *slog.Logger
	// Now returns the current time; tests replace it.
	Now func() time.Time
	// Metrics, if not nil, counts cycles, binds, evictions and failures.
	Metrics *Metrics

	// lastReason is the last waiting reason posted per pod, so an event is only
	// posted when the reason changes rather than every cycle.
	lastReason map[string]string
	// restored is set once the saved starvation tally has been loaded.
	restored bool
	// saved is the tally last written to pods, per job, to write only changes.
	saved map[string]int64
}

// tallyKeeper is a policy whose starvation tally can be saved and restored.
type tallyKeeper interface {
	Skipped() map[string]int64
	RestoreSkipped(map[string]int64)
}

// Result summarizes one cycle, for logs and tests.
type Result struct {
	Waiting, Bound, Failed, Evicted int
}

// Run calls Cycle every interval until ctx is done.
func (r *Runner) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		start := time.Now()
		res, err := r.Cycle(ctx)
		if ctx.Err() != nil {
			return // stopping: a cycle cut short by shutdown is not a failure
		}
		r.Metrics.cycleDone(res, time.Since(start), err)
		if err != nil && !errors.Is(err, context.Canceled) {
			r.Log.Error("cycle failed", "err", err)
		} else if res.Bound > 0 || res.Failed > 0 || res.Evicted > 0 {
			r.Log.Info("cycle", "waiting", res.Waiting, "bound", res.Bound, "evicted", res.Evicted, "failed", res.Failed)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Cycle reads the cluster, asks the policy what to do, evicts the pods it chose to
// stop and binds the pods it placed. A waiting pod gets an event when its reason
// changes. Evictions come first: their pods take a while to shut down, and the
// gang they make room for is placed in a later cycle, once they have gone.
func (r *Runner) Cycle(ctx context.Context) (Result, error) {
	var res Result
	nodes, pods, err := List(ctx, r.Client)
	if err != nil {
		return res, err
	}
	snap, errs := BuildSnapshot(nodes, pods)
	for _, e := range errs {
		r.Log.Warn("snapshot", "err", e)
	}
	snap.Now = r.now().Unix()

	byKey := make(map[string]*corev1.Pod, len(pods))
	for _, p := range pods {
		byKey[PodKey(p)] = p
	}
	work := FindWork(pods, r.SchedulerName)
	res.Waiting = len(work.Pending) + len(work.Incomplete)
	tk, keepsTally := r.Policy.(tallyKeeper)
	if keepsTally && !r.restored {
		// First cycle of this leader: load the tally the previous one saved.
		tk.RestoreSkipped(work.Skipped)
		r.saved = work.Skipped
		r.restored = true
	}
	for id, reason := range work.Incomplete {
		r.explain(byKey[id], reason)
	}
	r.forgetGone(byKey)
	if len(work.Pending) == 0 {
		return res, nil
	}

	d := r.Policy.Schedule(snap, work.Pending, work.Jobs)
	for _, id := range d.Evictions {
		p := byKey[id]
		if err := r.evict(ctx, p); err != nil {
			res.Failed++
			r.Log.Error("evict failed", "pod", id, "err", err)
			continue
		}
		res.Evicted++
		r.Recorder.Eventf(p, corev1.EventTypeNormal, "Preempted",
			"Evicted by %s to make room for higher-priority work or a team owed its share; "+
				"the job is placed again when there is room", r.SchedulerName)
	}
	for _, b := range d.Bindings {
		p := byKey[b.TaskID]
		if err := r.bind(ctx, p, b.Node); err != nil {
			res.Failed++
			r.Log.Error("bind failed", "pod", b.TaskID, "node", b.Node, "err", err)
			r.Recorder.Eventf(p, corev1.EventTypeWarning, "FailedBinding", "Binding to %s failed: %v", b.Node, err)
			continue
		}
		res.Bound++
		delete(r.lastReason, b.TaskID)
		r.Recorder.Eventf(p, corev1.EventTypeNormal, "Scheduled", "Placed on %s by %s", b.Node, r.SchedulerName)
	}
	for id, reason := range d.Pending {
		r.explain(byKey[id], reason)
	}
	if keepsTally {
		r.saveTally(ctx, tk.Skipped(), work, byKey)
	}
	return res, nil
}

// saveTally writes each waiting job's starvation tally onto its waiting pods when it
// has changed since it was last written, so a new leader can restore it.
func (r *Runner) saveTally(ctx context.Context, tally map[string]int64, work Work, pods map[string]*corev1.Pod) {
	if r.saved == nil {
		r.saved = map[string]int64{}
	}
	for jobID, gpus := range tally {
		job := work.Jobs[jobID]
		if job == nil || r.saved[jobID] == gpus {
			continue
		}
		patch := []byte(fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, SkippedAnn, strconv.FormatInt(gpus, 10)))
		ok := true
		for _, t := range job.Tasks {
			p := pods[t.ID]
			if p == nil || !Waiting(p, r.SchedulerName) {
				continue
			}
			if _, err := r.Client.CoreV1().Pods(p.Namespace).Patch(ctx, p.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
				ok = false
				r.Log.Warn("saving tally failed", "pod", t.ID, "err", err)
			}
		}
		if ok {
			r.saved[jobID] = gpus
		}
	}
}

// evict asks Kubernetes to stop pod p through the eviction API, which respects pod
// disruption budgets and gives the pod its grace period to shut down (and save a
// checkpoint). A pod already gone is not an error.
func (r *Runner) evict(ctx context.Context, p *corev1.Pod) error {
	if p == nil {
		return nil
	}
	err := r.Client.PolicyV1().Evictions(p.Namespace).Evict(ctx, &policyv1.Eviction{
		ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: p.Name},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// bind places pod p on node through the Kubernetes binding API, as any scheduler does.
func (r *Runner) bind(ctx context.Context, p *corev1.Pod, node string) error {
	if p == nil {
		return fmt.Errorf("pod no longer exists")
	}
	return r.Client.CoreV1().Pods(p.Namespace).Bind(ctx, &corev1.Binding{
		ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: p.Name, UID: p.UID},
		Target:     corev1.ObjectReference{Kind: "Node", Name: node},
	}, metav1.CreateOptions{})
}

// explain posts a FailedScheduling event with the scheduler's reason, the event
// kubectl describe shows for a waiting pod, unless it is the same as last time.
func (r *Runner) explain(p *corev1.Pod, reason string) {
	if p == nil || reason == "" {
		return
	}
	if r.lastReason == nil {
		r.lastReason = map[string]string{}
	}
	key := PodKey(p)
	if r.lastReason[key] == reason {
		return
	}
	r.lastReason[key] = reason
	r.Recorder.Event(p, corev1.EventTypeWarning, "FailedScheduling", reason)
}

// forgetGone drops remembered reasons of pods that no longer exist.
func (r *Runner) forgetGone(pods map[string]*corev1.Pod) {
	for key := range r.lastReason {
		if _, ok := pods[key]; !ok {
			delete(r.lastReason, key)
		}
	}
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
