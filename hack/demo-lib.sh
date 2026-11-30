#!/usr/bin/env bash
# Shared helpers for the demo scripts (hack/demo-*.sh). Each demo narrates what is
# happening, checks that the scheduler did the right thing, and cleans up after
# itself, so the demos double as end-to-end tests: `make demos` fails if any check does.
set -euo pipefail

CLUSTER="${CLUSTER:-gpu-sched}"
NS="${NS:-demo}"

# k runs kubectl against the demo cluster.
k() { kubectl --context "kind-$CLUSTER" "$@"; }

# say prints a narration line; step prints a numbered heading.
say() { printf '  %s\n' "$*"; }
step() { printf '\n\033[1m%s\033[0m\n' "$*"; }

# pass and fail report a check; fail stops the demo with an error.
pass() { printf '  \033[32mPASS\033[0m %s\n' "$*"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$*"; exit 1; }

# fresh_namespace deletes the demo namespace if it exists and creates it again.
fresh_namespace() {
  k delete namespace "$NS" --ignore-not-found --wait=true >/dev/null
  k create namespace "$NS" >/dev/null
}

# cleanup removes the demo namespace and everything in it.
cleanup() { k delete namespace "$NS" --ignore-not-found --wait=false >/dev/null 2>&1 || true; }

# count_pods SELECTOR PHASE prints how many pods matching SELECTOR are in PHASE.
count_pods() {
  k -n "$NS" get pods -l "$1" --field-selector="status.phase=$2" --no-headers 2>/dev/null | wc -l | tr -d ' '
}

# wait_for_phase SELECTOR PHASE N [SECONDS] waits until N pods matching SELECTOR are
# in PHASE, and fails the demo if that does not happen in time (default 60s).
wait_for_phase() {
  local sel=$1 phase=$2 want=$3 timeout=${4:-60}
  for ((i = 0; i < timeout * 2; i++)); do
    [[ "$(count_pods "$sel" "$phase")" == "$want" ]] && return 0
    sleep 0.5
  done
  fail "expected $want pods ($sel) to be $phase within ${timeout}s, have $(count_pods "$sel" "$phase")"
}

# show_pods SELECTOR lists matching pods with their machine and rack.
show_pods() {
  local racks
  racks=$(k get nodes -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.labels.topology\.gpu-scheduler\.io/rack}{"\n"}{end}')
  k -n "$NS" get pods -l "$1" -o jsonpath='{range .items[*]}{.metadata.name} {.status.phase} {.spec.nodeName}{"\n"}{end}' |
    while read -r pod phase node; do
      rack=$(grep "^${node:-none}=" <<<"$racks" | cut -d= -f2 || true) # a waiting pod has no machine
      printf '    %-28s %-8s %-20s %s\n' "$pod" "$phase" "${node:--}" "${rack:-}"
    done
}

# machines_of SELECTOR prints the distinct machines running matching pods.
machines_of() { k -n "$NS" get pods -l "$1" -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | { grep . || true; } | sort -u; }

# racks_of SELECTOR prints the distinct racks running matching pods.
racks_of() {
  machines_of "$1" | while read -r n; do
    k get node "$n" -o jsonpath='{.metadata.labels.topology\.gpu-scheduler\.io/rack}{"\n"}'
  done | sort -u
}

# gang_job NAME PODS GPUS [SCHEDULER] [EXTRA_SPEC] prints a Job manifest: PODS pods
# of GPUS GPUs each, one gang, that sleep until deleted.
gang_job() {
  local name=$1 pods=$2 gpus=$3 scheduler=${4:-gpu-scheduler} extra=${5:-}
  cat <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: $name
  namespace: $NS
spec:
  completions: $pods
  parallelism: $pods
  completionMode: Indexed
  backoffLimit: 0
  template:
    metadata:
      labels:
        demo-job: $name
        gpu-scheduler.io/gang-name: $name
      annotations:
        gpu-scheduler.io/gang-min-members: "$pods"
    spec:
      schedulerName: $scheduler
      restartPolicy: Never
      terminationGracePeriodSeconds: 1
$extra
      containers:
        - name: worker
          image: busybox:1.36
          command: ["sh", "-c", "trap 'exit 143' TERM; sleep 3600 & wait"]
          resources:
            limits:
              nvidia.com/gpu: $gpus
EOF
}

# require_scheduler checks gpu-scheduler is deployed and has a leader.
require_scheduler() {
  if ! k -n gpu-scheduler get lease gpu-scheduler -o jsonpath='{.spec.holderIdentity}' 2>/dev/null | grep -q .; then
    fail "gpu-scheduler is not running in the cluster; run 'make deploy' first"
  fi
}
