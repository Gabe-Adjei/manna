package k8s

// Leader election: when several copies of the scheduler run (for high
// availability), only the one holding a Kubernetes Lease schedules.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// LeaderConfig says which Lease the copies compete for.
type LeaderConfig struct {
	Namespace, Name string
	// Identity names this copy in the Lease; empty means hostname plus a random suffix.
	Identity string
}

// RunAsLeader blocks until ctx is done. It waits to hold the Lease, then calls lead
// with a context that is cancelled if leadership is lost. It returns an error if
// leadership was lost while ctx was still live: the caller should exit, so a copy
// that lost the Lease never keeps scheduling with stale state. On a clean stop
// the Lease is released at once, so another copy takes over without waiting.
func RunAsLeader(ctx context.Context, c kubernetes.Interface, cfg LeaderConfig, log *slog.Logger, lead func(context.Context)) error {
	id := cfg.Identity
	if id == "" {
		host, _ := os.Hostname()
		id = host + "_" + rand.String(5)
	}
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: cfg.Namespace, Name: cfg.Name},
		Client:     c.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: id},
	}
	lost := false
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock:            lock,
		ReleaseOnCancel: true,
		// The defaults kube-scheduler uses: a dead leader is replaced within ~15s.
		LeaseDuration: 15 * time.Second,
		RenewDeadline: 10 * time.Second,
		RetryPeriod:   2 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(leadCtx context.Context) {
				log.Info("became leader", "identity", id)
				lead(leadCtx)
			},
			OnStoppedLeading: func() {
				if ctx.Err() == nil {
					lost = true
				}
				log.Info("stopped leading", "identity", id)
			},
			OnNewLeader: func(current string) {
				if current != id {
					log.Info("waiting; another copy is leading", "leader", current)
				}
			},
		},
	})
	if err != nil {
		return fmt.Errorf("leader election: %w", err)
	}
	le.Run(ctx)
	if lost {
		return fmt.Errorf("lost leadership")
	}
	return nil
}
