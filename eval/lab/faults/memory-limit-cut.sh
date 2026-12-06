#!/usr/bin/env bash
# Breaks: rolls recommendationservice out with its memory limit cut to
# MEMORY_LIMIT (default 16Mi), half of the 33Mi it uses under the lab's load. The new pods are
# OOMKilled on start and crash loop, while the old pods keep serving. Waits
# for KubePodOOMKilled.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

limit=${MEMORY_LIMIT:-16Mi}
kubectl -n "$NS" set resources deployment/recommendationservice -c server \
  --limits=memory="$limit" --requests=memory="$limit" >/dev/null
echo "Rolled recommendationservice out with a memory limit of $limit."
wait_for_alert KubePodOOMKilled recommendationservice
capture_hint recommendationservice rollout-regression captured-memory-limit-cut
