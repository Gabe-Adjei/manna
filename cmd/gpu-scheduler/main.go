// Command gpu-scheduler is a gang-, topology- and fair-share-aware Kubernetes
// scheduler for GPU workloads. Pods opt in with spec.schedulerName.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"

	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/k8s"
)

// Set at build time with -ldflags "-X main.version=...".
var version = "dev"

// main parses flags, connects to the cluster and runs the scheduling loop until it
// is stopped. --print-cluster instead shows what it sees and would do, then exits.
func main() {
	schedulerName := flag.String("scheduler-name", "gpu-scheduler", "pods with this spec.schedulerName are scheduled by us")
	kubeconfig := flag.String("kubeconfig", "", "path to a kubeconfig file (default: in-cluster, then ~/.kube/config)")
	kubeContext := flag.String("context", "", "kubeconfig context to use (default: the current one)")
	printCluster := flag.Bool("print-cluster", false, "print the cluster as the scheduler sees it and what it would do (dry run), then exit")
	interval := flag.Duration("interval", time.Second, "how often to run a scheduling cycle")
	runFor := flag.Duration("run-for", 0, "stop after this long (default: run until stopped)")
	leaderElect := flag.Bool("leader-elect", true, "only schedule while holding the leader Lease, so several copies can run safely")
	leaseName := flag.String("lease-name", "gpu-scheduler", "name of the leader Lease")
	leaseNamespace := flag.String("lease-namespace", envOr("POD_NAMESPACE", "default"), "namespace of the leader Lease")
	metricsAddr := flag.String("metrics-addr", ":8080", "address for /metrics and /healthz (empty: off)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	client, err := k8s.Connect(*kubeconfig, *kubeContext)
	if err != nil {
		log.Error("connect", "err", err)
		os.Exit(1)
	}
	if *printCluster {
		if err := printClusterView(client, *schedulerName); err != nil {
			fmt.Fprintln(os.Stderr, "gpu-scheduler:", err)
			os.Exit(1)
		}
		return
	}
	log.Info("starting", "version", version, "schedulerName", *schedulerName, "interval", *interval)

	// Stop cleanly on Ctrl-C or when Kubernetes stops the pod.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *runFor > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *runFor)
		defer cancel()
	}

	// Events show up in kubectl describe pod, attributed to this scheduler.
	broadcaster := record.NewBroadcaster()
	broadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: client.CoreV1().Events("")})
	defer broadcaster.Shutdown()
	recorder := broadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: *schedulerName})

	metrics := &k8s.Metrics{}
	if *metricsAddr != "" {
		srv := &http.Server{Addr: *metricsAddr, Handler: metrics.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("metrics server", "err", err)
			}
		}()
		defer srv.Close()
	}

	// A fresh policy each time this copy starts leading: its memory (nominations)
	// must not carry over from a time it was not in charge; the starvation tally is
	// restored from the pods instead.
	lead := func(ctx context.Context) {
		metrics.SetLeader(true)
		defer metrics.SetLeader(false)
		r := &k8s.Runner{Client: client, SchedulerName: *schedulerName, Policy: core.NewScheduler(),
			Recorder: recorder, Log: log, Metrics: metrics}
		r.Run(ctx, *interval)
	}
	if !*leaderElect {
		lead(ctx)
	} else if err := k8s.RunAsLeader(ctx, client, k8s.LeaderConfig{Namespace: *leaseNamespace, Name: *leaseName}, log, lead); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
	log.Info("stopped")
}

// envOr returns the environment variable key, or def if it is not set.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// printClusterView reads the cluster once and prints, per machine, its rack and
// how many of its GPUs are in use and by which pods. Then it lists the jobs waiting
// for this scheduler and, as a dry run, where it would place them. Nothing changes.
func printClusterView(c kubernetes.Interface, schedulerName string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	nodes, pods, err := k8s.List(ctx, c)
	if err != nil {
		return err
	}
	snap, errs := k8s.BuildSnapshot(nodes, pods)
	for _, e := range errs {
		fmt.Fprintln(os.Stderr, "warning:", e)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MACHINE\tRACK\tGPUS USED\tACCEPTS PODS\tGPU PODS")
	for _, n := range snap.Nodes {
		var gpuPods []string
		for _, t := range n.Tasks() {
			if t.Request.GPU > 0 {
				gpuPods = append(gpuPods, fmt.Sprintf("%s(%d)", t.ID, t.Request.GPU))
			}
		}
		rack := n.Node.Rack
		if rack == "" {
			rack = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%d/%d\t%v\t%s\n", n.Node.Name, rack, n.Used.GPU, n.Node.Capacity.GPU,
			!n.Node.Unschedulable, strings.Join(gpuPods, " "))
	}
	if err := w.Flush(); err != nil {
		return err
	}

	work := k8s.FindWork(pods, schedulerName)
	fmt.Printf("\nWaiting for %s: %d pods in %d jobs ready, %d pods in incomplete gangs\n",
		schedulerName, len(work.Pending), len(work.Jobs), len(work.Incomplete))
	for _, id := range slices.Sorted(maps.Keys(work.Incomplete)) {
		fmt.Printf("  %s: %s\n", id, work.Incomplete[id])
	}
	if len(work.Pending) == 0 {
		return nil
	}
	d := core.NewScheduler().Schedule(snap, work.Pending, work.Jobs)
	fmt.Println("Dry run, nothing is changed:")
	for _, b := range d.Bindings {
		fmt.Printf("  would place %s on %s (%s)\n", b.TaskID, b.Node, snap.Node(b.Node).Node.Rack)
	}
	for _, id := range d.Evictions {
		fmt.Printf("  would evict %s\n", id)
	}
	for _, id := range slices.Sorted(maps.Keys(d.Pending)) {
		fmt.Printf("  %s waits: %s\n", id, d.Pending[id])
	}
	return nil
}
