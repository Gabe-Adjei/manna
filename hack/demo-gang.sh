#!/usr/bin/env bash
# Demo 1, gang scheduling: a 4 x 8-GPU training job only starts when all 4 pods fit.
# gpu-scheduler keeps it waiting whole while only 24 GPUs are free, then starts all
# 4 pods at once. The default scheduler, given the same job, places 3 and leaves
# them holding 24 GPUs that do nothing.
source "$(dirname "$0")/demo-lib.sh"
NS=demo-gang
trap cleanup EXIT
require_scheduler
fresh_namespace

step "1. Fill one machine, so 24 of the 32 GPUs are free"
gang_job blocker 1 8 | k apply -f - >/dev/null
wait_for_phase demo-job=blocker Running 1
show_pods demo-job=blocker

step "2. Submit a 32-GPU training job (4 pods x 8 GPUs) to gpu-scheduler"
gang_job train 4 8 | k apply -f - >/dev/null
sleep 4
show_pods demo-job=train
[[ "$(count_pods demo-job=train Running)" == 0 ]] || fail "gpu-scheduler placed part of the job"
pass "no pod placed: the job waits whole, holding no GPUs"
reason=$(k -n "$NS" get events --field-selector reason=FailedScheduling -o jsonpath='{.items[0].message}')
say "kubectl describe pod says: $reason"
[[ "$reason" == *"must start together"* ]] || fail "missing the gang reason in the pod's events"
pass "the reason is shown to the user"

step "3. Free the busy machine"
k -n "$NS" delete job blocker --wait=false >/dev/null
wait_for_phase demo-job=train Running 4 60
show_pods demo-job=train
[[ "$(machines_of demo-job=train | wc -l | tr -d ' ')" == 4 ]] || fail "expected one pod per machine"
pass "all 4 pods started together, one per machine"

step "4. For contrast: the same job with the default Kubernetes scheduler"
k -n "$NS" delete job train --wait=true >/dev/null
gang_job blocker 1 8 | k apply -f - >/dev/null
wait_for_phase demo-job=blocker Running 1
gang_job default-train 4 8 default-scheduler | k apply -f - >/dev/null
wait_for_phase demo-job=default-train Running 3 60
sleep 2
show_pods demo-job=default-train
[[ "$(count_pods demo-job=default-train Pending)" == 1 ]] || fail "expected the default scheduler to leave 1 pod pending"
pass "the default scheduler placed 3 of 4 pods: 24 GPUs held, no training can start (stranded)"

step "Done: gang scheduling never strands GPUs; the default scheduler does."
