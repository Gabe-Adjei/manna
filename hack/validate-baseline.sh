#!/usr/bin/env bash
# Validate the baseline model against the real default scheduler. Each story from
# pkg/sim/scenarios.go runs on the kind cluster with the default kube-scheduler (not
# gpu-scheduler) and the outcome is compared with what pkg/baseline predicts.
#
#   TRIALS=5 ./hack/validate-baseline.sh
#
# The deadlock story depends on the order the Job controller creates pods in, so it
# runs TRIALS times and reports every outcome rather than assuming one.
source "$(dirname "$0")/demo-lib.sh"
NS=validate-baseline
TRIALS="${TRIALS:-5}"
trap cleanup EXIT
mismatches=0

# running_of JOB prints how many of JOB's pods are running.
running_of() { count_pods "demo-job=$1" Running; }

# settle waits a few seconds for the default scheduler to place whatever it can.
settle() { sleep "${1:-6}"; }

step "Story 1: two 3 x 8-GPU Kubernetes Jobs submitted together (24 GPUs each, 32 in all)"
say "Model prediction: each job's pods are created together (as the Job controller does), so"
say "the first job gets 3 machines and runs; the other gets 1, stranding 8 GPUs."
deadlocks=0 one_ran=0 other=0 # plain counters: macOS ships bash 3.2, without associative arrays
for ((t = 1; t <= TRIALS; t++)); do
  fresh_namespace
  { gang_job job-a 3 8 default-scheduler; echo ---; gang_job job-b 3 8 default-scheduler; } | k apply -f - >/dev/null
  settle 8
  a=$(running_of job-a) b=$(running_of job-b)
  if [[ $a == 3 || $b == 3 ]]; then
    one_ran=$((one_ran + 1))
    say "trial $t: one job ran ($a+$b placed); the other is half-placed, stranding $((8 * (a + b - 3))) GPUs"
  elif [[ $a -gt 0 && $b -gt 0 ]]; then
    deadlocks=$((deadlocks + 1))
    say "trial $t: deadlock ($a+$b placed); neither runs, $((8 * (a + b))) GPUs stranded"
  else
    other=$((other + 1))
    say "trial $t: other ($a+$b placed)"
  fi
done
say "deadlock: $deadlocks, one job ran: $one_ran, other: $other (of $TRIALS trials)"
if [[ $one_ran == "$TRIALS" ]]; then
  pass "matches the model: one job runs, the other strands 8 GPUs, every time"
else
  printf '  \033[33mDIFFERS\033[0m the model predicts one job running every time; reality varies (see above)\n'
  mismatches=$((mismatches + 1))
fi

step "Story 1b: the same two jobs, but their pods created alternately (A, B, A, B, A, B)"
say "As when a training operator, or several users, create pods one at a time at once."
say "Model prediction: each job gets 2 machines, neither runs, all 32 GPUs stranded."
# pod NAME JOB prints a bare 8-GPU pod for the default scheduler, labeled as part of JOB.
pod() {
  cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $NS
  labels:
    demo-job: $2
spec:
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
interleaved_deadlocks=0
for ((t = 1; t <= TRIALS; t++)); do
  fresh_namespace
  for i in 0 1 2; do pod "a-$i" job-a; echo ---; pod "b-$i" job-b; echo ---; done | k apply -f - >/dev/null
  settle 8
  a=$(running_of job-a) b=$(running_of job-b)
  if [[ $a -gt 0 && $b -gt 0 && $a -lt 3 && $b -lt 3 ]]; then
    interleaved_deadlocks=$((interleaved_deadlocks + 1))
    say "trial $t: deadlock ($a+$b placed); neither runs, $((8 * (a + b))) GPUs stranded"
  else
    say "trial $t: no deadlock ($a+$b placed)"
  fi
done
if [[ $interleaved_deadlocks == "$TRIALS" ]]; then
  pass "with interleaved creation the real default scheduler deadlocks every time, as the model says"
else
  printf '  \033[33mDIFFERS\033[0m deadlocked in %d of %d trials\n' "$interleaved_deadlocks" "$TRIALS"
  mismatches=$((mismatches + 1))
fi

step "Story 2: stranding. One machine busy, then a 4 x 8-GPU job"
say "Model prediction: 3 of its 4 pods placed, 24 GPUs stranded until the machine frees."
fresh_namespace
gang_job finetune 1 8 default-scheduler | k apply -f - >/dev/null
wait_for_phase demo-job=finetune Running 1
gang_job pretrain 4 8 default-scheduler | k apply -f - >/dev/null
settle
p=$(running_of pretrain)
say "reality: $p of 4 pods placed"
if [[ $p == 3 ]]; then pass "matches the model: 3 placed, 24 GPUs stranded"; else
  printf '  \033[33mDIFFERS\033[0m expected 3 placed\n'; mismatches=$((mismatches + 1)); fi

step "Story 3: scattering. Twelve 1-GPU jobs"
say "Model prediction: spread evenly, 3 per machine, no machine left whole."
fresh_namespace
for i in $(seq -w 1 12); do gang_job "infer-$i" 1 1 default-scheduler | k apply -f - >/dev/null; done
settle
spread=$(for n in $(k get nodes -l '!node-role.kubernetes.io/control-plane' -o name | sed 's#node/##'); do
  k -n "$NS" get pods --field-selector "spec.nodeName=$n,status.phase=Running" --no-headers 2>/dev/null | wc -l | tr -d ' '
done | sort | tr '\n' ' ')
say "reality: pods per machine: $spread"
if [[ "$spread" == "3 3 3 3 " ]]; then pass "matches the model: 3 per machine"; else
  printf '  \033[33mDIFFERS\033[0m expected 3 3 3 3\n'; mismatches=$((mismatches + 1)); fi

step "Done: $mismatches stor$([[ $mismatches == 1 ]] && echo y || echo ies) differ from the model."
