#!/usr/bin/env bash
# Breaks: rolls productcatalogservice out to an image tag that doesn't exist.
# The new pod can't pull its image and waits in ImagePullBackOff, while the
# old pods keep serving. Waits for KubeContainerWaiting.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/../lib.sh"
require_cluster

image=us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/productcatalogservice:${BOUTIQUE_VERSION}0
kubectl -n "$NS" set image deployment/productcatalogservice server="$image" >/dev/null
echo "Rolled productcatalogservice out to $image, which doesn't exist."
wait_for_alert KubeContainerWaiting productcatalogservice
capture_hint productcatalogservice stuck-pods captured-image-pull-failure
