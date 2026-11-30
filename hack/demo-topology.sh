#!/usr/bin/env bash
# Demo 2, topology: a 2 x 8-GPU training job lands inside one rack, where its pods
# talk over faster links, even though machines in the other rack have room.
source "$(dirname "$0")/demo-lib.sh"
NS=demo-topology
trap cleanup EXIT
require_scheduler
fresh_namespace

step "1. Make one machine in rack-a half busy"
gang_job busy 1 4 | k apply -f - >/dev/null
wait_for_phase demo-job=busy Running 1
show_pods demo-job=busy
say "Empty machines now: one in rack-a, two in rack-b. Picking any two empty machines"
say "would likely split the job across racks; only rack-b can hold it whole."

step "2. Submit a 2-machine training job (2 pods x 8 GPUs)"
gang_job train 2 8 | k apply -f - >/dev/null
wait_for_phase demo-job=train Running 2
show_pods demo-job=train
racks=$(racks_of demo-job=train)
[[ "$(wc -l <<<"$racks" | tr -d ' ')" == 1 ]] || fail "the job was split across racks: $racks"
pass "both pods in $(tr -d '\n' <<<"$racks"): one rack, fast links between them"

step "Done: topology keeps a job's pods close together."
