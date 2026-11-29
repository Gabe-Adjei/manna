#!/usr/bin/env bash
# Emulate a small DGX SuperPOD on kind: 8 nvidia.com/gpu per worker, 2 nodes per rack.
# Idempotent: safe to re-run (kubelet restarts can drop extended-resource capacity).
set -euo pipefail
CLUSTER="${CLUSTER:-gpu-sched}"
GPUS_PER_NODE="${GPUS_PER_NODE:-8}"
NODES_PER_RACK="${NODES_PER_RACK:-2}"
GPU_MODEL="${GPU_MODEL:-H100-SXM}"
K="kubectl --context kind-$CLUSTER"

# Worker nodes in a stable order, so the same nodes land in the same racks every time.
workers=$($K get nodes -l '!node-role.kubernetes.io/control-plane' -o name | sort -V)
i=0
for n in $workers; do
  node="${n#node/}"
  # Rack letter from the worker index: workers 0-1 -> rack-a, 2-3 -> rack-b, ...
  rack="rack-$(printf "\\$(printf '%03o' $((97 + i / NODES_PER_RACK)))")"
  # Advertise GPUs on the node status, as the NVIDIA device plugin would on real hardware.
  $K patch node "$node" --subresource=status --type=json \
    -p "[{\"op\":\"add\",\"path\":\"/status/capacity/nvidia.com~1gpu\",\"value\":\"$GPUS_PER_NODE\"}]" >/dev/null
  # Topology labels the scheduler reads: rack, NVLink domain (one per machine) and GPU model.
  $K label node "$node" --overwrite \
    "topology.gpu-scheduler.io/rack=$rack" \
    "topology.gpu-scheduler.io/nvlink-domain=$node" \
    "node.gpu-scheduler.io/gpu-model=$GPU_MODEL" >/dev/null
  echo "$node: $GPUS_PER_NODE GPUs, $rack"
  i=$((i + 1))
done
