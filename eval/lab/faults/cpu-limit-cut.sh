#!/usr/bin/env bash
# Breaks: rolls currencyservice out with its CPU limit cut to CPU_LIMIT
# (default 10m), under half of the 23m it uses under the lab's load. Its pods stay
# up but are throttled, and every page that shows a price slows down. Waits
# for CPUThrottlingHigh.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

limit=${CPU_LIMIT:-10m}
kubectl -n "$NS" set resources deployment/currencyservice -c server \
  --limits=cpu="$limit" --requests=cpu="$limit" >/dev/null
echo "Rolled currencyservice out with a CPU limit of $limit."
wait_for_alert CPUThrottlingHigh currencyservice
capture_hint currencyservice cpu-throttling captured-cpu-limit-cut
