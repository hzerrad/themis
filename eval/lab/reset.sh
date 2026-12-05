#!/usr/bin/env bash
# Puts Online Boutique back as make lab-up deploys it, with no revisions left
# from an earlier fault, and lets it run before the next one.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/lib.sh"
require_cluster

kubectl delete namespace "$NS" --ignore-not-found --wait=true --timeout=300s >/dev/null
deploy_boutique
settle
