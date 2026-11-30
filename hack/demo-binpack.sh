#!/usr/bin/env bash
# Demo 3, bin-packing: twelve 1-GPU inference jobs fill as few machines as possible,
# keeping whole machines free for big training jobs. The default scheduler spreads
# the same jobs over every machine, so no machine has 8 GPUs left.
source "$(dirname "$0")/demo-lib.sh"
NS=demo-binpack
trap cleanup EXIT
require_scheduler

# run_inference SCHEDULER submits twelve 1-GPU jobs and waits for them to run.
run_inference() {
  for i in $(seq -w 1 12); do
    gang_job "infer-$i" 1 1 "$1" | k apply -f - >/dev/null
  done
  for i in $(seq -w 1 12); do wait_for_phase "demo-job=infer-$i" Running 1; done
}

# gpus_per_machine prints, per worker machine, how many of its GPUs the demo uses.
gpus_per_machine() {
  for n in $(k get nodes -l '!node-role.kubernetes.io/control-plane' -o name | sed 's#node/##' | sort); do
    used=$(k -n "$NS" get pods --field-selector "spec.nodeName=$n,status.phase=Running" --no-headers 2>/dev/null | wc -l | tr -d ' ')
    printf '    %-20s %s/8 GPUs in use\n' "$n" "$used"
  done
}

step "1. Twelve 1-GPU inference jobs through gpu-scheduler"
fresh_namespace
run_inference gpu-scheduler
gpus_per_machine
used=$(gpus_per_machine | grep -vc ' 0/8')
[[ "$used" == 2 ]] || fail "expected the jobs on 2 machines, they are on $used"
pass "packed onto 2 machines; 2 machines (16 GPUs) stay whole for big jobs"

step "2. The same twelve jobs through the default Kubernetes scheduler"
fresh_namespace
run_inference default-scheduler
gpus_per_machine
used=$(gpus_per_machine | grep -vc ' 0/8')
whole=$(gpus_per_machine | grep -c ' 0/8' || true)
say "spread over $used machines; machines left whole: $whole"
[[ "$used" -gt 2 ]] || fail "expected the default scheduler to spread the jobs"
pass "the default scheduler spreads them, leaving less room for 8-GPU pods"

step "Done: bin-packing keeps whole machines free for big jobs."
