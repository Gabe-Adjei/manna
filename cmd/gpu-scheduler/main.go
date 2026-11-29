// Command gpu-scheduler is a gang-, topology- and fair-share-aware Kubernetes
// scheduler for GPU workloads. Pods opt in with spec.schedulerName.
package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
)

// Set at build time with -ldflags "-X main.version=...".
var version = "dev"

// main parses flags and starts the scheduler. For now it only logs that it started;
// the Kubernetes connection (informers, binding pods, leader election) is Phase 5.
func main() {
	schedulerName := flag.String("scheduler-name", "gpu-scheduler", "pods with this spec.schedulerName are scheduled by us")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	log.Info("starting", "version", version, "schedulerName", *schedulerName)
	// Phase 3 wires up informers, the scheduling loop and the metrics server here.
}
