#!/usr/bin/env bash
# Breaks: as redis-killed-crashing, cartservice's liveness probe checks
# Redis; then, in the same minute, an unrelated rollout of cartservice lands
# (a log setting) and Redis stops. The new pods crash loop, and so would the
# old ones: the rollout is a coincidence, and rolling it back doesn't help.
# Waits for KubePodCrashLooping.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

cartservice_checks_redis
kubectl -n "$NS" set env deployment/cartservice Logging__LogLevel__Default=Information >/dev/null
kubectl -n "$NS" scale deployment/redis-cart --replicas=0 >/dev/null
echo "Rolled cartservice out with a new log setting, and stopped Redis."
wait_for_alert KubePodCrashLooping cartservice
capture_hint cartservice rollout-regression captured-redis-killed-during-rollout
