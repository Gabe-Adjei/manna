# gpu-scheduler

A Kubernetes scheduler for GPU workloads: gang scheduling, NVLink/rack topology
awareness, GPU bin-packing, and hierarchical fair-share queues with reclaim.

Status: Phases 1-6 complete. The scheduler (gang scheduling, starvation protection, GPU bin-packing, rack topology, fair share between teams, gang-aware preemption with reclaim) is benchmarked against the default scheduler (`go run ./cmd/gpusim -bench`), compared side by side in the dashboard, and runs inside a Kubernetes cluster with leader election. See [docs/PLAN.md](docs/PLAN.md) for the design.

**Results:** on realistic busy days jobs wait 21-31% less than with the default
scheduler and no GPU is ever stranded; a team flooding the cluster can no longer lock
others out (1 tick instead of 353). Every number, how to reproduce it, and the
assumptions behind it are in [RESULTS.md](RESULTS.md).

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
