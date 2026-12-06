#!/usr/bin/env bash
# Breaks: rolls checkoutservice out with a mistyped PORT (the letter O for a
# zero). The new version exits on start, as it can't listen on that port, and
# crash loops, while the old pods keep serving. Waits for KubePodCrashLooping.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

kubectl -n "$NS" set env deployment/checkoutservice PORT=5050O >/dev/null
echo "Rolled checkoutservice out with PORT=5050O."
wait_for_alert KubePodCrashLooping checkoutservice
capture_hint checkoutservice rollout-regression captured-bad-config-crash
