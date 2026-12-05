#!/usr/bin/env bash
# Deletes the fault lab's kind cluster, and everything in it.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/lib.sh"

if cluster_up; then
  kind delete cluster --name "$LAB_CLUSTER"
else
  echo "Cluster $LAB_CLUSTER is not running."
fi
