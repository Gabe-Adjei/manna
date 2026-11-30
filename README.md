# gpu-scheduler

A Kubernetes scheduler for GPU workloads: gang scheduling, NVLink/rack topology
awareness, GPU bin-packing, and hierarchical fair-share queues with reclaim.

Status: Phases 1-6 complete. The scheduler (gang scheduling, starvation protection, GPU bin-packing, rack topology, fair share between teams, gang-aware preemption with reclaim) is benchmarked against the default scheduler (`go run ./cmd/gpusim -bench`), compared side by side in the dashboard, and runs inside a Kubernetes cluster with leader election. See [docs/PLAN.md](docs/PLAN.md) for the design.

**Results:** on realistic busy days jobs wait 21-31% less than with the default
scheduler and no GPU is ever stranded; a team flooding the cluster can no longer lock
others out (1 tick instead of 353). Every number, how to reproduce it, and the
assumptions behind it are in [RESULTS.md](RESULTS.md).

## How it fits together

The scheduling logic in `pkg/core` imports nothing from Kubernetes, so the same code
runs in three places: the benchmark, the browser dashboard and the real cluster. The
default Kubernetes scheduler is modeled in `pkg/baseline`, checked against the real one,
and run through the same simulator for a like-for-like comparison.

```mermaid
flowchart LR
  subgraph logic["Scheduling logic"]
    core["pkg/core<br/>gpu-scheduler"]
    baseline["pkg/baseline<br/>model of the default scheduler"]
  end
  sim["pkg/sim<br/>simulator: workloads, clock, metrics"]
  gpusim["cmd/gpusim<br/>benchmark: RESULTS.md"]
  wasm["cmd/wasm + web/<br/>dashboard in the browser"]
  k8s["pkg/k8s<br/>Kubernetes adapter"]
  sched["cmd/gpu-scheduler<br/>2 copies, leader election"]
  api[("Kubernetes API")]

  sim --> core
  sim --> baseline
  gpusim --> sim
  wasm --> sim
  sched --> k8s
  k8s --> core
  k8s <--> api
```

Each second, the leader runs one scheduling cycle:

```mermaid
flowchart TD
  read["Read the cluster<br/>machines, racks, running and waiting pods"]
  gangs["Group waiting pods into jobs<br/>wait until all of a job's pods exist"]
  protect["Protect a starving job<br/>hold machines for it, emptiest rack first"]
  order["Order the jobs<br/>team owed the most GPUs first, then priority, then age"]
  place["Place each job whole or not at all<br/>one rack if possible, fullest machines first"]
  preempt["Still waiting? Evict whole lower-priority jobs,<br/>or take back GPUs another team borrowed"]
  act["Bind pods, evict pods, post events<br/>save the starvation tally on waiting pods"]

  read --> gangs --> protect --> order --> place --> preempt --> act
```

## Quick start

Needs Go 1.27+, Docker, kind and kubectl.

```sh
make kind-up   # 4 workers x 8 emulated H100s, 2 racks
make gpus      # show GPUs and racks per node
make all       # lint, test, build
make deploy    # build the image, load it into kind, run 2 copies of the scheduler
kubectl apply -f examples/training-job-32gpu.yaml
kubectl -n team-a get pods -o wide   # all 4 pods start together, one per machine
```

`make demos` runs the four interview demos (gang, topology, bin-packing, reclaim) on the
cluster, checking each result. `make validate` runs the simulator's failure stories
through the real default scheduler, to check the baseline model against reality.

More examples: `examples/batch-lowprio.yaml` then `examples/urgent-job.yaml` shows
gang-aware preemption. `gpu-scheduler --print-cluster` shows what the scheduler sees and,
as a dry run, what it would do.

## Dashboard

The simulator compiles to WebAssembly and runs in the browser. Needs Node 20+.

```sh
make web-deps  # once
make web-dev   # builds the wasm and serves the dashboard
```

Links can open a scenario at a given tick, for example `?scenario=stranding&t=20`.
