#!/usr/bin/env bash
# Breaks: stops Redis (redis-cart scaled to zero), as if it were killed and
# not coming back. cartservice's health check doesn't touch Redis, so its pods
# stay running and ready while every cart request fails, and the frontend
# fails every page with a cart. No pod alert fires, so Themis opens no
# incident for it. Waits until cartservice logs the Redis errors.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

kubectl -n "$NS" scale deployment/redis-cart --replicas=0 >/dev/null
echo "Stopped Redis: redis-cart has no pods."
wait_for 300 "cartservice logs the Redis errors" logs_show cartservice RedisConnectionException
capture_hint cartservice rollout-regression captured-redis-killed
