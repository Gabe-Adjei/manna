# gpu-scheduler

A Kubernetes scheduler for GPU workloads: gang scheduling, NVLink/rack topology
awareness, GPU bin-packing, and hierarchical fair-share queues with reclaim.

Status: Phase 4 complete. Gang scheduling, starvation protection, GPU bin-packing, rack topology, fair share between teams and gang-aware preemption with reclaim are built, benchmarked (`go run ./cmd/gpusim -bench`) and compared side by side with the default scheduler in the dashboard. See [docs/PLAN.md](docs/PLAN.md) for the design.

## Quick start

Needs Go 1.27+, Docker, kind and kubectl.

```sh
make kind-up   # 4 workers x 8 emulated H100s, 2 racks
make gpus      # show GPUs and racks per node
make all       # lint, test, build
```

## Dashboard

The simulator compiles to WebAssembly and runs in the browser. Needs Node 20+.

```sh
make web-deps  # once
make web-dev   # builds the wasm and serves the dashboard
```

Links can open a scenario at a given tick, for example `?scenario=stranding&t=20`.
