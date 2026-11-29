// Command gpusim replays GPU workloads through scheduling policies and prints
// a comparison. Today it runs the default-scheduler baseline; gpu-scheduler
// joins it in Phase 4.
package main

import (
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/gabeadjei/gpu-scheduler/pkg/baseline"
	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

func main() {
	seed := flag.Uint64("seed", 1, "random seed for the mixed workload and tie-breaking")
	jobs := flag.Int("jobs", 60, "number of jobs in the mixed workload")
	maxTicks := flag.Int64("max-ticks", 2000, "stop a run after this many ticks")
	load := flag.Float64("load", sim.DefaultLoad, "average cluster load of the mixed workload (1.0 = exactly full)")
	flag.Parse()

	scenarios := sim.Scenarios()
	scenarios[len(scenarios)-1] = sim.MixedAtLoad(*seed, *jobs, *load)

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "scenario\tpolicy\tticks\tfinished\tnever ran\tutilization\tstranded GPU-ticks\tmean wait\tp95 wait\t")
	for _, sc := range scenarios {
		for _, p := range []core.Policy{baseline.NewKubeDefault(*seed), core.NewScheduler()} {
			e, err := sim.New(sc.Nodes, sc.Jobs, p)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			s := e.Run(*maxTicks)
			fmt.Fprintf(w, "%s\t%s\t%d\t%d/%d\t%d\t%.1f%%\t%d\t%.1f\t%d\t\n",
				sc.Name, s.Policy, s.Ticks, s.Finished, s.Jobs, s.NeverRan, 100*s.Utilization,
				s.StrandedGPUTicks, s.MeanWait, s.P95Wait)
		}
	}
	w.Flush()
}
