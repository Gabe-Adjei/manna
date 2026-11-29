#!/usr/bin/env bash
# Create the kind cluster (if missing) and give it emulated DGX GPUs + topology.
set -euo pipefail
CLUSTER="${CLUSTER:-gpu-sched}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"

if kind get clusters | grep -qx "$CLUSTER"; then
  echo "cluster $CLUSTER already exists"
else
  kind create cluster --name "$CLUSTER" --config "$ROOT/kind-config.yaml" --wait 120s
fi

# Wait for every node, then add the emulated GPUs and rack labels.
kubectl --context "kind-$CLUSTER" wait --for=condition=Ready nodes --all --timeout=120s
CLUSTER="$CLUSTER" "$ROOT/hack/fake-gpus.sh"
