# GPU Scheduler — Project Plan & Design

Target audience for the project: NVIDIA DGX Cloud (Kubernetes-based GPU infrastructure).
Goal: a working, demoable, benchmarked Kubernetes GPU scheduler that shows you understand
the real problems of running training and inference fleets on GPU clusters.

Working name: `gpu-scheduler` (rename later if you like; `kubeflux`, `gangway`, etc.)

---

## 0. The one-paragraph pitch (what goes on the resume)

> Built a Kubernetes GPU scheduler in Go that places multi-node training jobs
> all-or-nothing (gang scheduling), keeps each job inside a single NVLink/rack
> topology domain, bin-packs GPUs to reduce fragmentation, and enforces
> hierarchical fair-share queues with over-quota borrowing and reclaim-by-preemption.
> Benchmarked against a FIFO baseline in a discrete-event simulator: X% higher GPU
> utilization, Y% fewer fragmented nodes, Z% lower median queue wait. Runs end-to-end
> on a 4-worker kind cluster with emulated DGX node shapes (8 GPUs/node).

The X/Y/Z are filled in by the simulator in Phase 5. Every claim must be reproducible
with one `make` target.

---

## 1. Why these features (the DGX Cloud lens)

DGX Cloud rents out clusters of DGX nodes (8× H100/B200 per node, NVLink/NVSwitch inside
the node, InfiniBand between nodes). The scheduling problems that actually hurt there:

| Problem on a GPU cluster | Feature that fixes it | Why the default kube-scheduler fails |
|---|---|---|
| A 32-GPU training job gets 24 GPUs, then waits forever for the last 8 while holding 24 idle | **Gang scheduling** (all-or-nothing) | kube-scheduler places pods one at a time, never thinks about the job |
| Job pods land on 4 nodes in 3 different racks → all-reduce bottlenecked on the slow links | **Topology-aware placement** | kube-scheduler has no notion of NVLink/rack domains |
| Many 1-GPU pods spread across all nodes → no node has 8 free GPUs for the next training job | **GPU bin-packing** (anti-fragmentation) | default scoring spreads pods (LeastAllocated) |
| Team A hogs the cluster; Team B's quota is useless because nothing is ever free | **Fair-share queues + reclaim** | kube-scheduler has ResourceQuota (hard caps) but no notion of *deserved share* or borrowing |
| Low-priority batch work blocks a production inference rollout | **Priority preemption (gang-aware)** | kube-scheduler preempts individual pods, which can leave a half-dead gang |

These five features map 1:1 to what NVIDIA's own open-source **KAI Scheduler**
(formerly Run:ai) does. That is deliberate: in an interview you can say "I built a
simplified KAI" and then discuss where yours differs.

---

## 2. Key architectural decision: standalone scheduler, not a kube-scheduler plugin

Two ways to build a custom scheduler on Kubernetes:

1. **Scheduler Framework plugin** — compile your plugins into a fork of kube-scheduler.
   Pros: production-standard. Cons: you must vendor `k8s.io/kubernetes` with ~30
   `replace` directives pinned to the cluster version; the framework schedules
   one pod at a time, so gang scheduling has to be bolted on via the `Permit`
   phase with timeouts (this is how the Coscheduling plugin works, and it is awkward).

2. **Standalone scheduler binary** — your own control loop with client-go informers;
   pods opt in via `spec.schedulerName: gpu-scheduler`. This is what Volcano, YuniKorn
   and KAI all do, precisely because they need to reason about *groups* of pods and
   *queues*, which the per-pod framework fights against.

**Decision: standalone.** We keep the framework's vocabulary (Filter → Score → Reserve →
Bind) as internal interfaces so the code is familiar to anyone who knows kube-scheduler.

Second decision: the core algorithm is **pure Go with no Kubernetes types in it**
(`pkg/core`). The Kubernetes layer (`pkg/k8s`) adapts Pods/Nodes into core types.
Payoff: the same core runs inside a simulator with no cluster, so we can unit-test
scheduling decisions deterministically and benchmark thousands of jobs in seconds.

---

## 3. How we emulate GPUs on kind (no real GPUs needed)

Kubernetes extended resources are just numbers on a node's `status.capacity`. The
documented way to advertise one is a PATCH to the node status subresource:

```
kubectl patch node gpu-sched-worker --subresource=status --type=json \
  -p '[{"op":"add","path":"/status/capacity/nvidia.com~1gpu","value":"8"}]'
```

The kubelet then admits pods requesting `nvidia.com/gpu: 1` and does the accounting.
Nothing actually touches a GPU; containers run `sleep`. We also label each worker
with a topology domain to emulate a DGX SuperPOD layout:

```
topology.gpu-scheduler.io/nvlink-domain=<node>      # 8 GPUs fully connected inside a node
topology.gpu-scheduler.io/rack=rack-a | rack-b      # 2 nodes per rack (IB leaf switch)
node.gpu-scheduler.io/gpu-model=H100-SXM
```

4 workers × 8 GPUs = a 32-GPU emulated cluster, 2 racks of 2 nodes.

---

## 4. Core scheduling model

### 4.1 Objects

- **Task** — one pod: GPU request, CPU/mem request, priority, queue, gang membership.
- **Gang** (a.k.a. PodGroup) — a named set of tasks with `minMembers`; schedule all
  `minMembers` or none. Declared by pod annotations (same approach the upstream
  Coscheduling plugin started with — no CRD required):
  ```
  gpu-scheduler.io/gang-name: llama-ft-1234
  gpu-scheduler.io/gang-min-members: "4"
  ```
  A pod with no gang annotation is a gang of size 1.
- **Queue** — a team/project. Mapped from namespace via a ConfigMap. Has
  `weight` (share of the cluster when contended) and `deservedGPUs` (guaranteed).
- **Snapshot** — immutable view of nodes + allocated tasks for one scheduling cycle.

### 4.2 The scheduling cycle (runs every N ms or on event)

```
1. Build snapshot of nodes & running tasks.
2. Collect pending gangs; compute each queue's current usage vs deserved share.
3. Order gangs:  (a) queues UNDER deserved share first (deficit, largest first)
                 (b) then by pod priority (desc)
                 (c) then FIFO by creation time
4. For each gang in order:
     a. For each task: Filter nodes (GPU fit, CPU/mem fit, nodeSelector, taints).
     b. Score feasible nodes:
          - GPUBinPack:   prefer nodes with fewest free GPUs *after* placement
          - Topology:     prefer the domain already chosen by this gang's earlier tasks
          - (tie) spread across racks only when a gang is bigger than a rack
     c. Reserve the best node in the snapshot (so sibling tasks see it taken).
     d. If ANY task has no feasible node → unreserve all → try Preemption (4.3).
     e. If still infeasible → leave whole gang Pending, emit a Kubernetes Event
        with the reason ("needs 32 GPUs, 24 free, largest free domain 16").
5. Commit: issue Bind calls for every task of every fully-placed gang.
```

### 4.3 Preemption & reclaim (gang-aware)

Two triggers, one mechanism:
- **Priority preemption**: pending gang P has higher priority than running gang V.
- **Reclaim**: P's queue is under its deserved share, V's queue is over its share
  (V was *borrowing* idle capacity — allowed, but revocable).

Algorithm: candidate victims = running gangs that are (lower priority) OR (over-quota
borrowers) — sorted cheapest first (lowest priority, then fewest GPUs, then youngest).
Greedily add victims to a hypothetical snapshot until P fits; then drop any victim whose
removal turns out unnecessary. Evict whole gangs only — never a partial gang, because a
half-evicted training job is pure waste. Graceful: evict via the Eviction API so PDBs
are respected; P is scheduled in the *next* cycle once victims have gone.

### 4.4 Fair share (the KAI / Run:ai model, simplified)

```
fairShare(q) = deserved(q) + weight(q)/Σweight × (idle capacity)
```
- A queue may exceed `deserved` by borrowing idle GPUs.
- Borrowed GPUs are reclaimable when a queue under its deserved share has pending work.
- Guaranteed GPUs (within `deserved`) are only lost to higher *priority*, never to reclaim.

This is the thing most "custom scheduler" side projects skip and the one infra teams
care about most, because it is what lets multiple teams share one expensive cluster.

### 4.5 Starvation protection for big gangs (built, Phase 4)

**Problem.** Gang scheduling lets small gangs backfill into gaps a big gang cannot use
yet. That is what keeps utilization high, but it starves the biggest gangs: a 32-GPU gang
needs the whole cluster free at once, and small jobs keep taking each GPU as it frees.
At realistic load, 32-GPU jobs waited 20-40% longer than under the default scheduler,
whose half-placed pods accidentally act as a reservation.

**Mechanism.** A gang that does not fit becomes *protected* once it has been overtaken
(see the trigger below). Only one gang is protected at a time. The scheduler holds machines
for it, emptiest first, until their capacity covers every pod: no new gang starts there,
running work finishes normally, and freed GPUs collect until the gang fits. Gangs that
could never fit get no hold. No run-time estimates are used, because real jobs rarely
declare them.

**Trigger (chosen by benchmark, not by guess).** Both candidates are relative to the
gang's own size, so neither needs an operator to tune a wait limit:

| Trigger | Rule | State |
|---|---|---|
| Snapshot (`TriggerNewerRunning`) | jobs that arrived later hold ≥ half its GPUs *right now* | none: recomputed from pod creation times |
| **Tally (`TriggerSkippedTally`, default)** | newer gangs have *started* on ≥ its full size of GPUs while it waited | a counter per waiting gang |

Rejected first: a fixed wait limit (needs tuning per load, and at 50 ticks dropped
utilization from 98% to 83%), and the snapshot rule at full size (almost never fired).

Benchmark, reproducible with
`go run ./cmd/gpusim -bench -days 16 -policies kube-default,gpu-scheduler-snapshot,gpu-scheduler`
(16 days × 300 jobs per load, 4×8-GPU cluster, both triggers with bin-packing on):

| Load | Scheduler | Never ran | Stuck days | Avg wait | Small-job avg | 32-GPU avg | 32-GPU worst |
|---|---|---|---|---|---|---|---|
| 85% | default kube-scheduler | 0 | 0/16 | 290 | 252 | 419 | 2159 |
| 85% | ours, snapshot trigger | 0 | 0/16 | 220 | 188 | 398 | 1762 |
| 85% | **ours, tally trigger** | 0 | 0/16 | **201** | **171** | **348** | **1554** |
| 95% | default kube-scheduler | 0 | 0/16 | 462 | 402 | 654 | 2700 |
| 95% | ours, snapshot trigger | 0 | 0/16 | 372 | 327 | 600 | 2307 |
| 95% | **ours, tally trigger** | 0 | 0/16 | **338** | **300** | **508** | **2097** |

**Corrections.** (1) Earlier versions of this table came from one-off scripts that
averaged only started jobs and did not report jobs that never ran. `gpusim -bench` now
reports "never ran" and "stuck days" next to every wait, and the engine stops and flags
a deadlocked run. (2) The default-scheduler rows were then shown deadlocking on 2 of 16
days at 95% load. Validation on a real cluster (Phase 6) showed that came from the
model creating same-tick jobs' pods alternately, which the Job controller does not do;
with pods created job by job, as observed, the default scheduler never got stuck, and
the rows above are rerun that way. The gpu-scheduler rows are unaffected.

The tally wins at 85% and 95% because it catches a slow trickle of short jobs that
start and finish before they ever pile up, which a snapshot never sees. At 70% the two
are about even. Protection costs small jobs some wait versus no protection; both are
still well ahead of the default.

**The catch: the tally is state, and must survive restarts (Phase 5).** Finished jobs
vanish from the cluster, so the tally cannot be recomputed from a snapshot; it lives in
the scheduler's memory. A restart (deploy, crash, node replacement, leader failover)
would reset every tally to zero, and a big gang close to protection would start over.
Frequent restarts could starve big gangs again. Fix, in the K8s adapter:

- Persist each waiting gang's tally on the gang itself as an annotation,
  `gpu-scheduler.io/skipped-gpus: "14"` (on the PodGroup, or on the first pod).
- On startup and leader takeover, load tallies from those annotations before the
  first scheduling cycle.
- Write only on meaningful changes (e.g. every 8 GPUs, and when crossing the trigger)
  to keep API writes cheap. Clear it when the gang starts.
- Test: restart the scheduler mid-run and check protection still fires on time.
- Fallback: if persistence is unavailable, run with `TriggerNewerRunning`, which needs
  no state.

### 4.6 GPU bin-packing (built, Phase 4)

Each pod goes on the machine with the **fewest** free GPUs that still fits it
(`NodeChoice: Pack`, the default), instead of the most (`Spread`, the default
kube-scheduler's LeastAllocated behavior). Small jobs share partly used machines, which
keeps whole machines free for the 8-GPU pods of big jobs.

- Fragmentation scenario: spreading leaves 5 free GPUs on every machine and the 2×8
  training job waits ~55 ticks; packing fills 1½ machines with the twelve 1-GPU pods,
  leaves two machines whole, and training starts the tick it arrives.
- Mixed workload (`gpusim -bench -days 16 -policies gpu-scheduler-spread,gpu-scheduler`):
  better than spreading on every metric at every load, but modestly, 2-7%. 85% load: avg
  wait 212 → 201, 32-GPU worst wait 1655 → 1554. 95%: avg 347 → 338, worst 2157 → 2097.
  The gain is small because every training and fine-tune pod already fills a whole
  machine, so packing only moves the small inference pods, and starvation protection
  already empties machines for big gangs.
- Honest claim: eliminates fragmentation in the scatter scenario; modest improvement on
  mixed workloads at no cost.

### 4.7 Topology (built, Phase 4)

**Why.** The pods of a training job exchange their updates every step (all-reduce),
and no pod starts the next step until everyone has. Links inside a machine (NVLink)
are fastest, links between machines in one rack are slower, and links between racks
slower again and shared with other jobs. A job split across racks waits on the slowest
link every step.

**Modeling it.** The simulator had no notion of link speed, so topology could not show
any effect. `Engine.SetCrossRackPenalty(p)` makes a job spanning several racks run at
`(1 - p)` speed per extra rack. This is an assumption, not a measurement, so it is off
by default and results are shown at several values. Utilization counts useful work, so
a slowed job does not look more efficient. Note that 32-GPU jobs need both racks of
this cluster and pay the penalty under every scheduler, which adds load: compare
schedulers within one penalty, not across penalties.

**Mechanism.**
1. A gang needing several machines is placed inside one rack when any rack has room;
   among those, the rack with the fewest free GPUs (packing at rack level).
2. If no rack has room right now but one could hold the gang, it waits for one, until
   it has been overtaken (the starvation tally); then it may start across racks. Gangs
   bigger than any rack never wait for one: the first version did, and deadlocked on
   7 of 16 days, which the "stuck days" column caught.
3. Machines held for a protected gang come from one rack when it fits.

Settings `IgnoreRacks`, `StartSplitRightAway` and `HoldAnywhere` switch each part off
for comparison.

**Results.** `gpusim -bench -days 16 -rack-penalty 0.2 -policies
kube-default,gpu-scheduler-norack,gpu-scheduler-besteffort,gpu-scheduler`
(best effort = steps 2 and 3 off):

| Load | Scheduler | Avg wait | 32-GPU avg | 32-GPU worst | 2-machine jobs split |
|---|---|---|---|---|---|
| 85% | default kube-scheduler | 596 | 816 | 3180 | 68% |
| 85% | ours, topology off | 434 | 619 | 2583 | 39% |
| 85% | ours, best-effort topology | 403 | 584 | 2460 | 16% |
| 85% | **ours, full topology (default)** | **391** | **572** | **2460** | **6%** |
| 95% | default kube-scheduler | 804 | 1093 | 3898 | 66% |
| 95% | ours, topology off | 645 | 833 | 3124 | 35% |
| 95% | ours, best-effort topology | 609 | 797 | 3017 | 15% |
| 95% | **ours, full topology (default)** | **598** | **790** | **3017** | **8%** |

Default-scheduler rows rerun with job-by-job pod creation (see Phase 6 validation);
they previously showed deadlocks on 2 of 16 days at 95%, an artifact of the model.

- Best-effort topology does most of the work: splitting falls from ~39% to ~15% and
  average wait improves ~7% at 85%. Waiting for a rack and holding in one rack cut
  splitting to 6-8% for a further 1-3%; differences that small are near the noise of
  16 days, but the split rate drop is clear.
- With no penalty, best-effort topology changes no wait at all (a 2-machine gang fills
  two whole machines either way), and waiting for a rack costs 1-3%. Kept on by default
  because real clusters do pay for cross-rack traffic.
- A 50% penalty overloads the cluster so heavily that runs become very long; not
  included.

### 4.8 Fair share between teams (built, Phase 4)

**Problem.** Ordering by priority then age lets one team that floods the queue lock
the others out. In the `noisy-neighbor` scenario team B submits 16 big jobs at tick 0;
team A's small jobs then wait 353 ticks on average, while using no GPUs at all.
Gang scheduling, packing and topology do not help: the problem is whose turn it is.

**Mechanism.** `TeamShares` gives every active team (pods running or waiting) an equal
slice of the cluster, or a fixed number of GPUs from `FixedShares`, with the others
splitting the rest. Nothing needs configuring. Waiting gangs are then tried team by
team, always from the team owed the most GPUs (deserved minus used), and a team's usage
rises as its gangs start, so freed GPUs are handed out in turn. Within a team the order
stays priority, then age. Taking borrowed GPUs back immediately needs preemption; until
then they return to the owed team as they free up.

**Two interactions with starvation protection, found by benchmark and fixed:**
1. *The tally mistook fairness for starvation.* When fair share let an owed team go
   ahead of another team's older job, the tally counted that as overtaking, protected
   the older job and held machines for it. Holding nearly doubled (28% to 47% of ticks)
   and average waits rose 20-26%. Fix: an overtake by a different team that was owed
   more GPUs is not counted; same-team overtakes still are.
2. *The hold leaked.* Protection was decided on reaching the protected gang, so gangs
   tried earlier, which fair share often puts first, took the machines being emptied.
   Protected big jobs waited 50-70% longer after protection. Fix: decide protection and
   the hold before placing any gang (`protect`), so the hold applies to everyone.

A third idea, counting every overtake for gangs bigger than their team's share, was
measured and dropped: mixed results within noise.

**Results.** Flood scenario: team A's average wait 353 → 73, team B's 150 → 180.
Mixed workload (`gpusim -bench -days 16 -policies gpu-scheduler-noteams,gpu-scheduler`,
no rack penalty; both teams send similar work, so fair share has little to correct):

| Load | Fair share | Avg wait | Small-job avg | 32-GPU avg | 32-GPU worst |
|---|---|---|---|---|---|
| 70% | off | 95 | 75 | 211 | 927 |
| 70% | **on (default)** | 98 | 75 | 236 | 1268 |
| 85% | off | 201 | 168 | 355 | 1576 |
| 85% | **on (default)** | 204 | 167 | 391 | 1924 |
| 95% | off | 340 | 299 | 516 | 2125 |
| 95% | **on (default)** | 351 | 299 | 586 | 2340 |

**The honest trade-off.** Average and small-job waits are within ~3% either way. The
cost falls on the biggest jobs: ~11-14% longer average waits and a worse worst case. A
32-GPU job is twice its team's fair share, so under fair share it can only run by
borrowing, and borrowing comes after other teams' fair claims. That is the inherent
price of the guarantee that no team can be locked out, which shared clusters usually
want (the reason tools like Kueue and Run:ai exist). `IgnoreTeams` turns it off.

**Note on earlier tables.** Sections 4.5-4.7 were measured before fair share existed;
`gpu-scheduler-noteams` reproduces those numbers.

### 4.9 Gang-aware preemption and reclaim (built, Phase 4)

**Problem.** Two scenarios. `urgent`: low-priority 2-node batch jobs fill the cluster
and a short high-priority job arrives. The default scheduler preempts single pods: the
urgent job starts in 1 tick but a batch job is left half-placed, stranding 336 GPU-ticks.
Without preemption ours strands nothing but the urgent job waits 390 ticks. `reclaim`:
team B borrows the whole cluster with long jobs; team A, owed half, waits 290 ticks.

**Mechanism.** After placement, each gang still waiting (highest priority first) may
evict running jobs, always whole jobs:
- *Priority preemption*: any job of strictly lower priority.
- *Reclaim*: if the gang's team is owed at least the gang's size, jobs of equal or lower
  priority from teams borrowing beyond their share, never pushing a team below its share.

`ChooseVictims` picks the cheapest set by trial placement: lowest priority level first,
then the victim that lets the gang fit (or fit more pods), ties by fewest GPUs then
newest; finally any unneeded victim is spared. The gang is nominated and tried first
next cycle, ignoring holds, once the victims have gone (like kube-scheduler's nominated
node, because evicted pods take time to stop). `NoPreemption`, `NoReclaim` and
`VictimOrder` switch parts off or change the order.

**Results.** `urgent`: one whole batch job evicted, urgent job starts in 1 tick, nothing
stranded. `reclaim`: team A starts in 1 tick (was 290); two of team B's four jobs are
evicted, leaving it its half. `noisy-neighbor`: team A's average wait 73 → 1.

Busy days with priorities and a realistic eviction cost
(`gpusim -bench -days 16 -urgent 0.2 -low 0.3 -evict-cost 10 -policies
gpu-scheduler-nopreempt,gpu-scheduler`): 20% of jobs urgent, 30% low priority, and every
eviction throws away 10 ticks of work (the work since the last checkpoint).

| Load | Preemption | Urgent avg | Avg wait | Low-prio avg | GPU use | Lost GPU-ticks/day |
|---|---|---|---|---|---|---|
| 85% | off | 50 | 243 | 544 | 76.6% | 0 |
| 85% | **on (default)** | **18** | 322 | 892 | 72.9% | 10,511 |
| 95% | off | 54 | 363 | 866 | 79.4% | 0 |
| 95% | **on (default)** | **19** | 493 | 1386 | 75.4% | 9,118 |

**The honest trade-off.** Urgent jobs wait ~64% less; everyone else waits ~33% longer and
low-priority work ~65% longer, because evicted jobs redo work and queue again. With free
evictions the cost looked like ~10%; modeling the restart cost (`SetEvictionCost`)
showed it is much larger, and it grows the less often jobs checkpoint. The cost only
appears when users mark jobs urgent: with equal priorities preemption never fires, and
reclaim on busy days evicts only ~15-20 pods a day for at most ~4% longer waits. So the
policy decision stays with the users, through priorities, as in Kubernetes.

**Measured and dropped:**
- *Size-first victim order* (fewest GPUs before priority): within 1-2% of priority-first
  on a three-level workload. Placement dominates which victim helps; kept as an option.
- *Spreading evictions* (prefer jobs evicted fewer times): no effect, since usually only
  one job frees the right machines. Removed.
- *Cooldown after (re)start*: 10-25 ticks no help; 50 ticks halved evictions and cut
  waits 7-11% but doubled urgent waits (18 → 37). A policy dial with no clear default;
  removed for simplicity.

**Known tail.** About 2% of jobs are evicted 3+ times, mostly low-priority ones.

---

## 5. Repository layout

```
gpu-scheduler/
├── cmd/
│   ├── gpu-scheduler/      main.go — flags, informers, leader election, metrics server
│   ├── gpusim/             main.go — discrete-event simulator CLI
│   └── wasm/               main.go — exports pkg/core + pkg/sim to the browser (GOOS=js GOARCH=wasm)
├── pkg/
│   ├── baseline/           faithful model of the default kube-scheduler (the thing we beat)
│   ├── core/               pure scheduling logic, zero k8s imports
│   │   ├── types.go        Task, Gang, Queue, NodeInfo, Snapshot
│   │   ├── filter.go       resource fit, selectors, taints
│   │   ├── score.go        GPUBinPack, Topology, Spread
│   │   ├── gang.go         all-or-nothing placement
│   │   ├── preempt.go      victim selection (priority + reclaim)
│   │   ├── fairshare.go    queue share math & gang ordering
│   │   ├── cycle.go        the scheduling cycle
│   │   └── *_test.go       table-driven tests for each
│   ├── k8s/                adapter: informers → core types; Bind/Evict/Events
│   ├── metrics/            Prometheus collectors
│   ├── sim/                workload generators, event loop, report
│   └── api/                read-only HTTP/JSON + server-sent events for the live dashboard
├── web/                    front end: Vite + React + TypeScript
│   ├── src/components/     ClusterGrid, JobQueue, QueueShares, PolicyCompare, Timeline
│   ├── src/engine/         wasm loader (demo mode) and SSE client (live mode)
│   └── public/             built scheduler.wasm + wasm_exec.js
├── deploy/
│   ├── rbac.yaml  deployment.yaml  configmap-queues.yaml  servicemonitor.yaml
├── hack/
│   ├── kind-up.sh          create cluster + fake GPUs + topology labels
│   ├── fake-gpus.sh        the status PATCH loop
│   └── demo-*.sh           scripted demos (gang, topology, reclaim, preemption)
├── examples/               training-job-32gpu.yaml, inference.yaml, batch-lowprio.yaml
├── docs/                   PLAN.md (this), DESIGN.md, RESULTS.md, diagrams
├── .github/workflows/ci.yaml   vet + test + build + kind e2e
├── Dockerfile  Makefile  go.mod  README.md
```

---

## 6. Build phases

| Phase | Deliverable | Done when |
|---|---|---|
| 1. Scaffold ✅ | go.mod, Makefile, Dockerfile, CI skeleton, kind-up.sh with fake GPUs + labels | `make kind-up` shows 4 nodes × 8 `nvidia.com/gpu` |
| 2. Baseline + engine ✅ | `pkg/core` types and snapshot, `pkg/baseline` model of the default kube-scheduler, `pkg/sim` step-by-step engine and scenarios | tests show the baseline stranding GPUs, fragmenting and deadlocking |
| 3. Front end ✅ | Go→WASM bridge and `web/` dashboard showing the baseline live | the failure scenarios are visible in a browser |
| 4. gpu-scheduler policy ✅ | gang, topology, bin-pack, fair share, preemption, added one at a time, each visible side by side | each feature has tests and a visible win in the UI |
| 5. K8s adapter ✅ | informers, Bind, Evict, Events, leader election, metrics, persist the starvation tally as a gang annotation (4.5) | `kubectl apply -f examples/training-job-32gpu.yaml` → 4 pods Running on one rack |
| 6. Demos + validation ✅ | 4 scripted demos; same workload through the real default scheduler and the baseline model, placements compared | demos pass; baseline model matches the real scheduler |
| 7. Results + polish | `gpusim` benchmark vs baseline in RESULTS.md, README, diagram, GitHub Pages deploy, resume bullets | someone else can clone & run in 10 min |

**Why this order.** The baseline comes first because the comparison is the point: the
project claims to beat the default kube-scheduler, so we model it faithfully before writing
anything to beat it. The UI comes second so every scheduler feature is visible the moment it lands.

**Baseline fidelity notes.** The model copies kube-scheduler's default profile: priority-then-age
queue order, one pod per cycle, NodeResourcesFit LeastAllocated + BalancedAllocation scoring on
CPU and memory only (GPUs are not scored by default), the 100m/200Mi non-zero request defaults,
random tie-breaking, and DefaultPreemption victim selection. PDBs, affinities and topology spread
are omitted because the GPU workloads here don't use them. Where the model must assume something,
it assumes in the default scheduler's favor (for example, evicted jobs resume from a checkpoint).

### Phase 5 notes: running on Kubernetes (built)

`pkg/k8s` is the only package that imports Kubernetes libraries (client-go v0.37); the
scheduling code is the same `pkg/core` the simulator and dashboard run.

- **Reading the cluster.** Nodes become `core.Node` (allocatable GPUs/CPU/memory, rack
  and GPU-model labels; NoSchedule/NoExecute taints and cordons mean "no new pods").
  Every pod holding resources is recorded, whoever scheduled it (`Snapshot.Record`
  skips the fit check: the cluster is what it is). Pods being deleted are `Leaving`.
- **Waiting pods.** Pods with `schedulerName: gpu-scheduler` form gangs by the
  `gpu-scheduler.io/gang-name` label; the namespace is the team. A gang waits until all
  its pods exist (`gpu-scheduler.io/gang-min-members`), so part of a gang is never placed.
- **The loop.** Every second: read, schedule, evict, bind (binding API), and post events:
  `Scheduled`, `Preempted`, and `FailedScheduling` with the scheduler's reason, only when
  the reason changes. Preemption plans as if `Leaving` pods were gone and never picks
  them again, so a preemptor waits for its victims instead of evicting more.
- **Safety.** Leader election on a Lease (only the holder schedules; a copy that loses it
  exits). The starvation tally is saved on waiting pods
  (`gpu-scheduler.io/skipped-gpus`) and restored by a new leader. `/metrics` and
  `/healthz` (a leader with no cycle for 30 s is unhealthy).
- **Deployment.** `deploy/`: least-privilege RBAC (each rule commented) and a 2-replica
  Deployment, non-root, read-only filesystem. `make deploy` builds, loads and rolls out.

**Verified on the kind cluster:** `kubectl apply -f examples/training-job-32gpu.yaml`
puts all 4 pods Running, one per machine, about 2 seconds after submission; a second
32-GPU job waits whole with the reason in `kubectl describe`; the urgent job evicts
exactly one whole batch job and starts ~2 s later, and the Job controller recreates the
evicted pods (after its ~20 s delay) as a waiting gang; deleting the leader pod hands
over in under a second.

**Simplifications, to revisit if the project grows:**
- Each cycle lists all nodes and pods. Fine for this cluster; a large one should use
  informers (a watched local cache).
- Binding is per pod (Kubernetes has no atomic multi-pod bind). If a bind fails midway,
  the next cycle sees the bound pods as running members and places the rest as a gang,
  so a brief partial placement is possible.
- Taint tolerations are not modeled: a tainted node takes none of our pods.
- Metrics are hand-written Prometheus text, not the client library.

### Phase 6: demos and validation (done)

**Demos.** `make demos` runs four scripted stories against the scheduler deployed in
kind (`hack/demo-*.sh`); each narrates, checks its outcome and cleans up, so they are
also end-to-end tests. All four pass. Two include a live contrast with the real default
scheduler: given the 4×8 gang with 24 GPUs free it placed 3 pods and stranded 24 GPUs;
given twelve 1-GPU jobs it spread them 3 per machine. The reclaim demo found a real bug:
fair share counted CPU-only namespaces (kube-system and the like) as teams, diluting
every team's share about five ways on a real cluster; only GPU users count now.

**Validating the baseline model** (`hack/validate-baseline.sh`): the simulator's
failure stories run through the real default scheduler on the kind cluster.

| Story | Model said | Real default scheduler | |
|---|---|---|---|
| Stranding: one machine busy, then a 4×8 job | 3 placed, 24 GPUs stranded | 3 placed, 24 stranded | match |
| Scattering: twelve 1-GPU jobs | 3 per machine | 3, 3, 3, 3 | match |
| Two 3×8 Jobs submitted together | both half-placed, deadlock | **one job ran, the other stranded 8 GPUs (5 of 5 trials)** | **differed** |
| Same two jobs, pods created alternately | deadlock | deadlock, 32 GPUs stranded (3 of 3 trials) | match |

The model created the pods of jobs arriving together alternately; the Job controller
creates one job's pods after the other's, and the default scheduler, which places pods
oldest first, then finishes one job before starting the next. That made the model
harsher on the default scheduler than reality, against the rule that it should err in
the default's favor. Fix: pods are now created job by job, matching what was observed;
`Scenario.InterleavedPods` keeps alternating creation for the deadlock story, whose
description says so. Deadlock is real when pods are created one at a time by several
creators at once (training operators, several users), not with plain Jobs.

Effect on results: average waits barely moved (default scheduler at 85%: 291 → 290),
but the default scheduler's 2 deadlocked days out of 16 at 95% load disappeared, and
with them that claim. gpu-scheduler's numbers are unchanged. The headline still holds:
at 95% load jobs wait 21% less than with the default scheduler (366 vs 462 ticks) with
more GPU time doing useful work (83.5% vs 80.6%), and nothing stranded.

### The four demos (what you show in an interview)
1. **Gang**: submit a 4×8-GPU job onto a cluster with 24 GPUs free → stays Pending with a
   clear Event; free 8 GPUs → all 4 pods bind in the same cycle. Default scheduler would
   have bound 3 and stranded them.
2. **Topology**: submit a 2×8 job → both pods land in the same rack even though other
   nodes have room.
3. **Bin-packing**: submit twelve 1-GPU inference pods → they fill 2 nodes instead of
   spreading across 4, leaving 16 contiguous GPUs free.
4. **Reclaim**: team-b (deserved 16) borrows all 32 GPUs with low-prio batch; team-a
   submits a 16-GPU job → scheduler evicts exactly enough team-b gangs, team-a runs.

---

## 7. Front end: making it visitable

A scheduler has no UI, so a recruiter clicking a resume link sees only code. The front end
fixes that with one dashboard that runs in two modes.

### 7.1 Demo mode (the public link)
- `pkg/core` and `pkg/sim` compile to WebAssembly. The browser runs the real scheduler
  against an emulated 32-GPU cluster. No server, no cluster, no hosting cost.
- Hosted on GitHub Pages, deployed by a CI workflow on every push to main.
- Because it is the same Go code as the real scheduler, the demo cannot drift from it.

### 7.2 Live mode (for interviews and screen-shares)
- The scheduler serves a read-only API: `GET /api/snapshot` and `GET /api/events` (SSE).
- The same UI points at `localhost` and shows the kind cluster scheduling real pods.
- Read-only on purpose: the UI never creates or deletes pods, so exposing it is harmless.

### 7.3 Screens
1. **Cluster grid**: 2 racks × 2 nodes × 8 GPU squares, colored by job, animated as gangs land.
2. **Job queue**: pending gangs with the scheduler's reason ("needs 32, largest free domain 16").
3. **Team shares**: bar per queue showing deserved vs used vs borrowed GPUs.
4. **Policy compare**: same workload under FIFO and gpu-scheduler side by side, with live
   utilization, fragmentation and wait-time charts. This is the screen that sells the project.
5. **Scenario buttons**: the four demos from section 6 as one-click presets, plus "submit job".

### 7.4 Why not host a live cluster publicly
An always-on cluster needs a paid VM, exposes an API server to the internet, and goes down
when you stop paying. The WASM demo is free, permanent and shows identical behavior.

## 8. Stretch goals (only if time; each is a good interview talking point)

- **MIG / fractional GPU**: treat `nvidia.com/mig-1g.10gb` as a separate resource class.
- **DRA (Dynamic Resource Allocation)**: the Kubernetes-native successor to device
  plugins; mention in README how the design would move to ResourceClaims.
- **Backfill**: let small short jobs run in holes while a big gang waits (needs
  runtime estimates).
- **PodGroup CRD** instead of annotations, with status reporting.
- **Real GPU test**: run once on a cloud GPU VM with the NVIDIA device plugin to prove
  nothing is emulation-specific.

---

## 9. Risks / things to watch

- kubelet may reconcile away extended-resource capacity on restart → `fake-gpus.sh`
  is idempotent and the demos call it first.
- Two schedulers in one cluster: only pods with `schedulerName: gpu-scheduler` are ours.
  Never touch default-scheduled pods, but *do* count their GPU usage in the snapshot.
- Preemption flapping: add a per-gang "recently preempted" cooldown and only reclaim
  when the pending gang will actually fit afterwards.
- Keep the simulator honest: same `pkg/core` code path, no separate "fast path".
- Scheduler state must survive restarts: the starvation tally (4.5) is in memory until
  Phase 5 persists it on the gang. Anything else stateful added later needs the same.
- Benchmark at realistic load (70-95%). The first mixed workload was ~670% of capacity,
  where every queue grows forever and wait comparisons mean little.
