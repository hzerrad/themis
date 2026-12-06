#!/usr/bin/env bash
# Breaks: rolls adservice out with a liveness probe too tight for it: checked
# as soon as the container starts, every second, with a 1s timeout and no
# second chance. The JVM needs about 2s before it answers, so the kubelet
# kills every run before it is up: a restart storm with nothing wrong in the
# app. (Checked after 2s instead, a run sometimes comes up in time and the
# storm stops.) Waits for KubePodCrashLooping.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

kubectl -n "$NS" patch deployment adservice --type=json -p '[
  {"op": "replace", "path": "/spec/template/spec/containers/0/livenessProbe/initialDelaySeconds", "value": 0},
  {"op": "replace", "path": "/spec/template/spec/containers/0/livenessProbe/periodSeconds", "value": 1},
  {"op": "replace", "path": "/spec/template/spec/containers/0/livenessProbe/timeoutSeconds", "value": 1},
  {"op": "replace", "path": "/spec/template/spec/containers/0/livenessProbe/failureThreshold", "value": 1}
]' >/dev/null
echo "Rolled adservice out with a liveness probe checked at start, every second, with a 1s timeout."
wait_for_alert KubePodCrashLooping adservice
capture_hint adservice probe-restart-storm captured-probe-timeout-tight
