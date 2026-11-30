// Command gpusim replays GPU workloads through scheduling policies and prints a
// comparison.
//
//	gpusim                 every scenario once, default scheduler vs gpu-scheduler
//	gpusim -bench          many mixed-workload days per load level, aggregated
//
// Bench mode is the source of the numbers in docs/PLAN.md. It never hides a job
// that did not start: those are counted in "never ran", a deadlocked day is
// counted in "stuck days", and wait times cover only jobs that started.
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/gabeadjei/gpu-scheduler/pkg/baseline"
	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// evictionCost is the -evict-cost flag, applied to every engine newEngine builds.
var evictionCost int64

// benchSeeds are the days used for every published benchmark, so results stay comparable.
var benchSeeds = []uint64{1, 7, 42, 3, 99, 5, 11, 23, 13, 17, 29, 31, 37, 41, 43, 47}

// policies are the schedulers gpusim can run, by name.
var policies = map[string]func(seed uint64) core.Policy{
	"kube-default":               func(seed uint64) core.Policy { return baseline.NewKubeDefault(seed) },
	"gpu-scheduler":              func(uint64) core.Policy { return core.NewScheduler() },
	"gpu-scheduler-spread":       func(uint64) core.Policy { return &core.Scheduler{NodeChoice: core.Spread} },
	"gpu-scheduler-norack":       func(uint64) core.Policy { return &core.Scheduler{IgnoreRacks: true} },
	"gpu-scheduler-noteams":      func(uint64) core.Policy { return &core.Scheduler{IgnoreTeams: true} },
	"gpu-scheduler-nopreempt":    func(uint64) core.Policy { return &core.Scheduler{NoPreemption: true} },
	"gpu-scheduler-noreclaim":    func(uint64) core.Policy { return &core.Scheduler{NoReclaim: true} },
	"gpu-scheduler-sizefirst":    func(uint64) core.Policy { return &core.Scheduler{VictimOrder: core.SizeFirst} },
	"gpu-scheduler-nowait":       func(uint64) core.Policy { return &core.Scheduler{StartSplitRightAway: true} },
	"gpu-scheduler-holdanywhere": func(uint64) core.Policy { return &core.Scheduler{HoldAnywhere: true} },
	"gpu-scheduler-besteffort": func(uint64) core.Policy {
		return &core.Scheduler{StartSplitRightAway: true, HoldAnywhere: true}
	},
	"gpu-scheduler-snapshot": func(uint64) core.Policy {
		return &core.Scheduler{Trigger: core.TriggerNewerRunning}
	},
}

// main reads the flags and runs either bench mode or one pass over every scenario.
func main() {
	bench := flag.Bool("bench", false, "run many mixed-workload days per load and aggregate")
	seed := flag.Uint64("seed", 1, "random seed for the mixed workload and tie-breaking (single-run mode)")
	jobs := flag.Int("jobs", 0, "jobs per mixed-workload day (default 60, or 300 in bench mode)")
	maxTicks := flag.Int64("max-ticks", 200000, "stop a run after this many ticks")
	load := flag.Float64("load", sim.DefaultLoad, "average cluster load of the mixed workload, single-run mode (1.0 = exactly full)")
	loads := flag.String("loads", "0.7,0.85,0.95", "comma-separated loads, bench mode")
	days := flag.Int("days", 8, fmt.Sprintf("mixed-workload days per load, bench mode (max %d)", len(benchSeeds)))
	penalty := flag.Float64("rack-penalty", 0, "speed lost per extra rack a job spans, in [0, 1)")
	urgent := flag.Float64("urgent", 0, "share of mixed-workload jobs made urgent (high priority), bench mode")
	low := flag.Float64("low", 0, "share of mixed-workload jobs made low priority (background), bench mode")
	evictCost := flag.Int64("evict-cost", 0, "ticks of progress a job loses each time it is evicted")
	names := flag.String("policies", "kube-default,gpu-scheduler", "comma-separated schedulers: "+strings.Join(policyNames(), ", "))
	flag.Parse()

	pols, err := parsePolicies(*names)
	if err != nil {
		fail(err)
	}
	if *bench {
		if *jobs == 0 {
			*jobs = 300
		}
		ls, err := parseLoads(*loads)
		if err != nil {
			fail(err)
		}
		if *days < 1 || *days > len(benchSeeds) {
			fail(fmt.Errorf("-days must be 1..%d", len(benchSeeds)))
		}
		evictionCost = *evictCost
		runBench(pols, ls, benchSeeds[:*days], *jobs, *maxTicks, *penalty, *urgent, *low)
		return
	}
	if *jobs == 0 {
		*jobs = 60
	}
	evictionCost = *evictCost
	runScenarios(pols, *seed, *jobs, *load, *maxTicks, *penalty)
}

// runScenarios runs each built-in scenario once per scheduler and prints one row
// per run. The mixed scenario uses the given seed, job count and load.
func runScenarios(pols []string, seed uint64, jobs int, load float64, maxTicks int64, penalty float64) {
	scenarios := sim.Scenarios()
	scenarios[len(scenarios)-1] = sim.MixedAtLoad(seed, jobs, load)

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "scenario\tscheduler\tticks\tfinished\tnever ran\tstuck\tutilization\tstranded GPU-ticks\tmean wait\tp95 wait\tteam-a wait\tteam-b wait\t")
	for _, sc := range scenarios {
		for _, name := range pols {
			e := newEngine(sc, policies[name](seed), penalty)
			s := e.Run(maxTicks)
			res := e.JobResults()
			fmt.Fprintf(w, "%s\t%s\t%d\t%d/%d\t%d\t%s\t%.1f%%\t%d\t%.1f\t%d\t%s\t%s\t\n",
				sc.Name, name, s.Ticks, s.Finished, s.Jobs, s.NeverRan, yesNo(s.Stuck), 100*s.Utilization,
				s.StrandedGPUTicks, s.MeanWait, s.P95Wait, teamWait(res, "team-a"), teamWait(res, "team-b"))
		}
	}
	w.Flush()
}

// row aggregates one scheduler at one load over many days.
type row struct {
	util                   float64
	jobs, neverRan, stuck  int
	waitSum, waitN         int64
	smallSum, smallN       int64
	bigSum, bigN, bigWorst int64
	twoPart, twoPartSplit  int
	urgentSum, urgentN     int64
	lowSum, lowN           int64
	evictions              int
	maxJobEvictions        int // most pod evictions suffered by any single job
	lost                   int64
}

// runBench runs every scheduler on the same mixed-workload days at each load and
// prints one aggregated row per scheduler and load. Every scheduler sees exactly
// the same jobs, so differences come from scheduling alone.
func runBench(pols []string, loads []float64, seeds []uint64, jobs int, maxTicks int64, penalty, urgent, low float64) {
	fmt.Printf("%d days x %d jobs per load, cross-rack penalty %.2f, urgent share %.2f, low-priority share %.2f\n",
		len(seeds), jobs, penalty, urgent, low)
	fmt.Println("Waits cover jobs that started; read them next to 'never ran' and 'stuck days'.")
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "load\tscheduler\tGPU use\tnever ran\tstuck days\tavg wait\tsmall avg\t32-GPU avg\t32-GPU worst\t2-part split\turgent avg\tlow-prio avg\tevicted pods/day\tmost evictions, one job\tlost GPU-steps/day\t")
	for _, load := range loads {
		for _, name := range pols {
			var r row
			for _, seed := range seeds {
				sc := sim.MixedAtLoad(seed, jobs, load)
				if urgent > 0 || low > 0 {
					sc = sim.MarkPriorities(sc, seed, urgent, low)
				}
				e := newEngine(sc, policies[name](seed), penalty)
				s := e.Run(maxTicks)
				r.add(s, e.JobResults(), len(seeds))
			}
			fmt.Fprintf(w, "%.0f%%\t%s\t%.1f%%\t%d/%d\t%d/%d\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%d\t%d\t\n",
				100*load, name, 100*r.util, r.neverRan, r.jobs, r.stuck, len(seeds),
				avg(r.waitSum, r.waitN), avg(r.smallSum, r.smallN), avg(r.bigSum, r.bigN), r.bigWorst,
				pct(r.twoPartSplit, r.twoPart), avg(r.urgentSum, r.urgentN), avg(r.lowSum, r.lowN), r.evictions/len(seeds), r.maxJobEvictions, r.lost/int64(len(seeds)))
		}
	}
	w.Flush()
}

// add folds one day into the row. Jobs that never started are counted in neverRan
// by the summary and left out of the wait averages, which is why the table shows
// "never ran" and "stuck days" next to every wait.
func (r *row) add(s sim.Summary, results []sim.JobResult, days int) {
	r.util += s.Utilization / float64(days)
	r.jobs += s.Jobs
	r.neverRan += s.NeverRan
	r.evictions += s.Evictions
	r.lost += s.LostGPUTicks
	if s.Stuck {
		r.stuck++
	}
	for _, j := range results {
		r.maxJobEvictions = max(r.maxJobEvictions, j.Evictions)
		if j.Wait < 0 {
			continue
		}
		r.waitSum += j.Wait
		r.waitN++
		if j.GPUs <= 8 {
			r.smallSum += j.Wait
			r.smallN++
		}
		if j.GPUs == 32 {
			r.bigSum += j.Wait
			r.bigN++
			r.bigWorst = max(r.bigWorst, j.Wait)
		}
		switch j.Priority {
		case sim.UrgentPriority:
			r.urgentSum += j.Wait
			r.urgentN++
		case sim.LowPriority:
			r.lowSum += j.Wait
			r.lowN++
		}
		if j.Pods == 2 {
			r.twoPart++
			if j.StartRacks > 1 {
				r.twoPartSplit++
			}
		}
	}
}

// newEngine builds a simulator for one scenario and scheduler, exiting on bad input.
func newEngine(sc sim.Scenario, p core.Policy, penalty float64) *sim.Engine {
	e, err := sim.New(sc.Nodes, sc.Jobs, p)
	if err != nil {
		fail(err)
	}
	if err := e.SetCrossRackPenalty(penalty); err != nil {
		fail(err)
	}
	if err := e.SetEvictionCost(evictionCost); err != nil {
		fail(err)
	}
	return e
}

// teamWait is the average wait of one team's jobs that started, or "-" if none did.
func teamWait(results []sim.JobResult, queue string) string {
	var sum, n int64
	for _, r := range results {
		if r.Queue == queue && r.Wait >= 0 {
			sum += r.Wait
			n++
		}
	}
	return avg(sum, n)
}

// avg returns sum/n rounded to a whole number, or "-" when there is nothing to average.
func avg(sum, n int64) string {
	if n == 0 {
		return "-"
	}
	return strconv.FormatInt((sum+n/2)/n, 10)
}

// pct formats k out of n as a percentage, or "-" when n is zero.
func pct(k, n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", 100*float64(k)/float64(n))
}

// yesNo prints a bool for the table.
func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// parseLoads turns "0.7,0.85" into [0.7 0.85], rejecting anything that is not a positive number.
func parseLoads(s string) ([]float64, error) {
	var out []float64
	for _, f := range strings.Split(s, ",") {
		v, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("bad load %q", f)
		}
		out = append(out, v)
	}
	return out, nil
}

// parsePolicies turns "kube-default,gpu-scheduler" into a list of known scheduler names.
func parsePolicies(s string) ([]string, error) {
	var out []string
	for _, n := range strings.Split(s, ",") {
		n = strings.TrimSpace(n)
		if _, ok := policies[n]; !ok {
			return nil, fmt.Errorf("unknown scheduler %q (have: %s)", n, strings.Join(policyNames(), ", "))
		}
		out = append(out, n)
	}
	return out, nil
}

// policyNames lists the schedulers in a fixed order for help text and errors.
func policyNames() []string {
	return []string{"kube-default", "gpu-scheduler", "gpu-scheduler-noteams", "gpu-scheduler-nopreempt", "gpu-scheduler-noreclaim", "gpu-scheduler-sizefirst", "gpu-scheduler-norack", "gpu-scheduler-nowait",
		"gpu-scheduler-holdanywhere", "gpu-scheduler-besteffort", "gpu-scheduler-spread", "gpu-scheduler-snapshot"}
}

// fail prints an error and exits with status 1.
func fail(err error) {
	fmt.Fprintln(os.Stderr, "gpusim:", err)
	os.Exit(1)
}
