#!/usr/bin/env bash
# Demo 4, reclaim: team B borrows the whole cluster while team A is idle. When team A
# submits a job, gpu-scheduler evicts exactly enough of team B's jobs to give team A
# its half, and team B's evicted jobs come back as waiting jobs.
source "$(dirname "$0")/demo-lib.sh"
TEAM_A=demo-team-a
TEAM_B=demo-team-b
cleanup() { k delete namespace "$TEAM_A" "$TEAM_B" --ignore-not-found --wait=false >/dev/null 2>&1 || true; }
trap cleanup EXIT
require_scheduler
k delete namespace "$TEAM_A" "$TEAM_B" --ignore-not-found --wait=true >/dev/null
k create namespace "$TEAM_A" >/dev/null
k create namespace "$TEAM_B" >/dev/null

# batch_job NAME prints a 1-pod, 8-GPU team-b job whose evicted pod is recreated
# rather than failing the job, as a checkpointing training job would want.
batch_job() {
  cat <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: $1
  namespace: $TEAM_B
spec:
  backoffLimit: 0
  podFailurePolicy:
    rules:
      - action: Ignore
        onPodConditions:
          - type: DisruptionTarget
  template:
    metadata:
      labels:
        demo-job: $1
    spec:
      schedulerName: gpu-scheduler
      restartPolicy: Never
      terminationGracePeriodSeconds: 1
      containers:
        - name: worker
          image: busybox:1.36
          command: ["sh", "-c", "trap 'exit 143' TERM; sleep 3600 & wait"]
          resources:
            limits:
              nvidia.com/gpu: 8
EOF
}

step "1. Team B (deserves half: 16 GPUs) borrows the whole cluster with 4 x 8-GPU jobs"
for i in 1 2 3 4; do batch_job "long-$i" | k apply -f - >/dev/null; done
NS=$TEAM_B wait_for_phase 'demo-job' Running 4
NS=$TEAM_B show_pods demo-job

step "2. Team A, owed its half, submits a 2 x 8-GPU job"
NS=$TEAM_A gang_job train 2 8 | k apply -f - >/dev/null
NS=$TEAM_A wait_for_phase demo-job=train Running 2 60
NS=$TEAM_A show_pods demo-job=train
pass "team A runs on its half of the cluster"

step "3. What happened to team B"
NS=$TEAM_B show_pods demo-job
running=$(NS=$TEAM_B count_pods demo-job Running)
[[ "$running" == 2 ]] || fail "expected team B to keep exactly its half (2 jobs running), it has $running"
pass "exactly 2 of team B's jobs were evicted; it keeps its own half (16 GPUs)"
evicted=$(k -n "$TEAM_B" get events --field-selector reason=Preempted -o jsonpath='{range .items[*]}{.involvedObject.name}{"\n"}{end}' | sort -u | wc -l | tr -d ' ')
say "Preempted events on team B's pods: $evicted"
[[ "$evicted" == 2 ]] || fail "expected 2 evicted pods, saw $evicted"
say "Team B's evicted jobs are recreated by Kubernetes and wait until there is room."

step "Done: a team gets its share back right away, and only borrowed GPUs are taken."
