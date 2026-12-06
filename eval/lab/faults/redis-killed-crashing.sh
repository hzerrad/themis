#!/usr/bin/env bash
# Breaks: first rolls cartservice out with a liveness probe that checks Redis,
# and lets it run healthy for 3 minutes; then stops Redis. Every cartservice
# run now fails its liveness probe and is restarted: a crash loop caused by a
# dependency, with nothing wrong in cartservice's latest rollout. Waits for
# KubePodCrashLooping.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

cartservice_checks_redis
kubectl -n "$NS" scale deployment/redis-cart --replicas=0 >/dev/null
echo "Stopped Redis: redis-cart has no pods."
wait_for_alert KubePodCrashLooping cartservice
capture_hint cartservice rollout-regression captured-redis-killed-crashing
