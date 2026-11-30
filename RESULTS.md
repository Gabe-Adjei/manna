# Results

gpu-scheduler compared with the default Kubernetes scheduler on a simulated 32-GPU
cluster (4 machines × 8 H100s, 2 racks) and on a real Kubernetes cluster (kind, with
emulated GPUs). Every number here can be reproduced with the commands in
[Reproducing](#reproducing). Measured at commit `132c366`.

## Summary

- **No stranded GPUs.** The default scheduler places a training job's pods one at a time,
  so a job can hold GPUs while waiting for its last pod. On a real cluster it placed 3 of
  a 4-pod job's pods and left 24 GPUs idle. gpu-scheduler places all of a job's pods or
  none, and stranded nothing in every scenario and every benchmark run.
- **Shorter waits on busy days.** On realistic mixed workloads, jobs wait **21-31% less**
  than with the default scheduler (85% load: 201 vs 290 ticks on average), with more of
  the GPU time spent on useful work (85% load: 80.3% vs 78.3%).
- **Faster training when racks matter.** If a job split across racks runs 20% slower,
  jobs wait **37% less** than with the default scheduler at 85% load, because only 5% of
  2-machine jobs are split across racks, against 68%.
- **Teams cannot lock each other out.** When one team floods the cluster, the other
  team's jobs wait **1 tick instead of 353**, and the flooding team waits 182 instead of 150.
- **Urgent work without waste.** An urgent job evicts exactly one whole lower-priority
  job and starts the next tick, where the default scheduler evicts single pods and strands
  the rest of the job.
- **Checked against reality.** The model of the default scheduler matches the real one
  on every validation story, after one correction (below). The scheduler runs inside
  Kubernetes with leader election, and four scripted demos pass on a real cluster.

## Setup

- **Cluster.** 4 machines, 8 GPUs each, 2 machines per rack: the shape of a small DGX
  pod. The kind cluster in `hack/` emulates the same shape.
- **Default scheduler.** `pkg/baseline` models kube-scheduler's default profile: pods in
  priority-then-age order, one at a time, scored on CPU and memory only (GPUs are not
  scored by default), random tie-breaking, and pod-level preemption. It is validated
  against the real kube-scheduler (see [On a real cluster](#on-a-real-cluster)).
- **Busy days.** 300 jobs from two teams, arriving at random: 45% small inference (1-4
  GPUs), 30% single-machine fine-tunes (8 GPUs), 15% 2-machine and 10% 4-machine training
  runs. Arrivals are spaced so the cluster is asked for 70%, 85% or 95% of its capacity on
  average. 16 different days (random seeds) per load; both schedulers see the same jobs.
- **Time** is in ticks, the simulator's step. A job needs a fixed number of ticks of
  work and only progresses while all of its pods are placed.

## Scenarios

Hand-built stories, each exposing one failure of the default scheduler
(`go run ./cmd/gpusim`).

| Scenario | Default scheduler | gpu-scheduler |
|---|---|---|
| **Deadlock**: two 3×8 jobs, pods created alternately | both half-placed forever, 32 GPUs stranded | one runs, then the other; done at tick 40 |
| **Stranding**: a 4×8 job while one machine is busy | 3 pods hold 24 idle GPUs for ~29 ticks (696 GPU-ticks wasted); a 2×8 job behind them waits 68 | nothing held; the 2×8 job starts at once; all done 10 ticks sooner |
| **Fragmentation**: twelve 1-GPU jobs, then a 2×8 job | 1-GPU jobs spread 3 per machine; the 2×8 job waits 55 ticks | packed onto 1½ machines; the 2×8 job starts at once |
| **One team floods the cluster** | the other team's jobs wait 353 ticks on average | 1 tick (the flooding team: 150 → 182) |
| **Urgent job** among low-priority batch jobs | starts in 1 tick, but a batch job is left half-running: 336 GPU-ticks stranded | starts in 1 tick; one whole batch job evicted; nothing stranded |
| **Taking back borrowed GPUs** | the owed team waits 290 ticks | 1 tick; the borrowing team keeps its own half |

The deadlock needs pods created alternately, as training operators or several users
creating pods at once do. Plain Kubernetes Jobs submitted together do not deadlock: one
runs and the other strands 8 GPUs (checked on a real cluster).

## Busy days

`go run ./cmd/gpusim -bench -days 16 -policies kube-default,gpu-scheduler`

| Load | Scheduler | GPU time doing work | Avg wait | Small jobs (≤ 8 GPUs) | 32-GPU jobs | 32-GPU worst | 2-machine jobs split across racks |
|---|---|---|---|---|---|---|---|
| 70% | default | 69.4% | 127 | 110 | **195** | 1356 | 65% |
| 70% | gpu-scheduler | **69.6%** | **93** | **71** | 228 | **1272** | **3%** |
| 85% | default | 78.3% | 290 | 252 | 419 | 2159 | 72% |
| 85% | gpu-scheduler | **80.3%** | **201** | **165** | **397** | **1937** | **5%** |
| 95% | default | 80.6% | 462 | 402 | 654 | 2700 | 62% |
| 95% | gpu-scheduler | **83.5%** | **366** | **311** | **619** | **2366** | **5%** |

No jobs failed to run and no day got stuck under either scheduler. At 70% load the
biggest jobs wait longer with gpu-scheduler (228 vs 195): see [Trade-offs](#trade-offs).

### When a job split across racks runs slower

Same days, with a job whose pods span two racks running at 80% speed
(`-rack-penalty 0.2`):

| Load | Scheduler | GPU time doing work | Avg wait | 32-GPU jobs | 2-machine jobs split |
|---|---|---|---|---|---|
| 85% | default | 70.7% | 596 | 816 | 68% |
| 85% | gpu-scheduler | **75.4%** | **376** | **645** | **5%** |
| 95% | default | 71.9% | 804 | 1093 | 66% |
| 95% | gpu-scheduler | **76.5%** | **609** | **922** | **5%** |

A 4-machine job needs both racks of this cluster and pays the slowdown under either
scheduler.

### With urgent and low-priority work

Same days with 20% of jobs urgent and 30% low priority, and every eviction costing
10 ticks of work (the work since the last checkpoint): `-urgent 0.2 -low 0.3
-evict-cost 10`.

| Load | Scheduler | Urgent avg | Avg wait | Low-priority avg | GPU time doing work | Work lost to evictions (GPU-ticks/day) |
|---|---|---|---|---|---|---|
| 85% | default | **8** | 673 | 1910 | 67.4% | 15,243 |
| 85% | gpu-scheduler, no preemption | 50 | **243** | **544** | **76.6%** | 0 |
| 85% | gpu-scheduler | 18 | 322 | 892 | 72.9% | 10,511 |
| 95% | default | **9** | 799 | 2125 | 70.5% | 12,366 |
| 95% | gpu-scheduler, no preemption | 54 | **363** | **866** | **79.4%** | 0 |
| 95% | gpu-scheduler | 19 | 493 | 1386 | 75.4% | 9,118 |

Preemption cuts urgent waits by ~64% at the cost of ~33% longer waits for everyone else,
because evicted jobs redo work and queue again. It only fires when users mark jobs
urgent. The default scheduler starts urgent jobs fastest by evicting single pods, at the
cost of stranding the rest of those jobs, more lost work, and the longest waits overall.

## On a real cluster

On kind with emulated GPUs (`make kind-up deploy`), with two copies of gpu-scheduler
running under leader election:

- **The goal test.** `kubectl apply -f examples/training-job-32gpu.yaml`: all 4 pods
  Running, one per machine, about 2 seconds after submission.
- **Demos** (`make demos`), each checking its own result:
  gang (waits whole with 24 GPUs free, then starts all 4 pods; the real default scheduler
  places 3 and strands 24 GPUs), topology (a 2-machine job lands in one rack), bin-packing
  (twelve 1-GPU jobs on 2 machines; the real default scheduler spreads them 3 per
  machine), and reclaim (exactly 2 of the borrowing team's 4 jobs evicted).
- **Preemption.** An urgent job evicted exactly one whole batch job and started about
  2 seconds later; the Job controller recreated the evicted pods, which waited as a gang.
- **Failover.** Deleting the leader pod handed scheduling to the other copy in 0.7 seconds.
- **Validating the model** (`make validate`): the simulator's stories through the real
  default scheduler.

| Story | Real default scheduler | Model |
|---|---|---|
| One machine busy, then a 4×8 job | 3 placed, 24 GPUs stranded | same |
| Twelve 1-GPU jobs | 3 per machine | same |
| Two 3×8 Jobs submitted together | one runs, the other strands 8 GPUs (every trial) | same |
| The same pods created alternately | deadlock, 32 GPUs stranded (every trial) | same |

## Trade-offs

- **The biggest jobs.** Small jobs fill gaps a 32-GPU job cannot use (backfill), which
  starves the biggest jobs. Starvation protection holds machines for a job that keeps
  being overtaken, and fair share gives each team its slice; together the biggest jobs
  still wait longer than with the default scheduler at 70% load (228 vs 195 ticks),
  though less at 85% and 95%. A 32-GPU job is the whole cluster here, so any policy that
  keeps GPUs busy makes it wait for a gap.
- **Fair share** costs the biggest jobs ~11-14% longer waits on mixed days, in exchange
  for no team ever being locked out.
- **Preemption** costs everyone else ~33% under a 10-tick eviction cost; the cost grows
  the less often jobs checkpoint.

## Assumptions and corrections

These numbers come from a model; what it assumes, and what was fixed along the way:

- **Assumed, not measured:** the 20% cross-rack slowdown and the 10-tick eviction cost.
  Both are settings, shown at the stated values; neither is on in the headline table.
- **Emulated hardware.** The kind cluster has emulated GPUs: placements, evictions and
  timing of the scheduler are real, training speed is not. Real-hardware slowdowns
  should be measured before quoting the rack-penalty results as speedups.
- **One cluster shape and one job mix.** A bigger cluster or a different mix (fewer
  whole-cluster jobs, say) would shift the numbers.
- **Corrections made**, each recorded in [docs/PLAN.md](docs/PLAN.md):
  1. The first mixed workload asked for ~670% of the cluster's capacity, which makes
     every wait comparison meaningless; it now targets a set load.
  2. Early benchmark scripts averaged only jobs that started, hiding jobs that never ran;
     every table now reports jobs that never ran and days that got stuck.
  3. The model created the pods of jobs submitted together alternately, which made the
     default scheduler deadlock on 2 of 16 busy days. The real Job controller creates one
     job's pods after the other's, and the default scheduler then does not deadlock; the
     model now matches, and that claim was withdrawn.

## Reproducing

Needs Go 1.27+; the cluster results also need Docker, kind and kubectl.

```sh
go run ./cmd/gpusim                                    # scenarios
go run ./cmd/gpusim -bench -days 16                    # busy days, 70/85/95% load
go run ./cmd/gpusim -bench -days 16 -loads 0.85,0.95 -rack-penalty 0.2
go run ./cmd/gpusim -bench -days 16 -loads 0.85,0.95 -urgent 0.2 -low 0.3 -evict-cost 10 \
  -policies kube-default,gpu-scheduler-nopreempt,gpu-scheduler

make kind-up deploy                                    # the real cluster
kubectl apply -f examples/training-job-32gpu.yaml
make demos                                             # four demos, self-checking
make validate                                          # model vs real default scheduler
```

Each benchmark takes under a minute per load. Seeds are fixed, so results are identical
from run to run. `-policies` also accepts variants with one feature switched off
(`gpu-scheduler-spread`, `-noteams`, `-norack`, `-nopreempt`, `-noreclaim`, ...) to see
what each contributes; the design and per-feature results are in
[docs/PLAN.md](docs/PLAN.md), sections 4.5-4.9.
