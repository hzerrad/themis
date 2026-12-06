# shellcheck shell=bash
# Shared by the fault lab's scripts, which source it. Every command names the
# lab's own kind cluster, so no other cluster, or the current kubectl context,
# is ever touched.
set -euo pipefail

LAB_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd) || exit 1
REPO_DIR=$(cd "$LAB_DIR/../.." && pwd) || exit 1
cd "$REPO_DIR" || exit 1

# Directories the lab refuses to run in, separated by colons, such as a
# checkout that must stay untouched.
for refused in ${THEMIS_LAB_REFUSE_DIRS//:/ }; do
  if [ "$REPO_DIR" = "$(cd "$refused" 2>/dev/null && pwd)" ]; then
    echo "lab: refusing to run in $REPO_DIR, listed in THEMIS_LAB_REFUSE_DIRS" >&2
    exit 1
  fi
done

LAB_CLUSTER=${LAB_CLUSTER:-themis-lab}
case "$LAB_CLUSTER" in
  themis-lab*) ;;
  *) echo "lab: LAB_CLUSTER must start with themis-lab, so the lab never touches another cluster" >&2; exit 1 ;;
esac
LAB_CONTEXT=kind-$LAB_CLUSTER
NS=${LAB_NAMESPACE:-boutique}

# Google's microservices-demo (Online Boutique), Apache-2.0. The release
# manifest pins every image of the app by version; Redis's is pinned here.
BOUTIQUE_VERSION=v0.10.7
BOUTIQUE_SHA256=ae3c20181c051048e6a5cae51fa530681affa4043ba60ae95d4f39e1262f2744
BOUTIQUE_URL=https://raw.githubusercontent.com/GoogleCloudPlatform/microservices-demo/$BOUTIQUE_VERSION/release/kubernetes-manifests.yaml
REDIS_IMAGE=redis:7.4.2-alpine
# The load generator's simulated shoppers. The release's 10 leave every
# service nearly idle, too little for a CPU limit to bite; see the README.
LAB_USERS=${LAB_USERS:-100}
LAB_CACHE=${LAB_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/themis-lab}

# The Prometheus make monitoring-up installs, reached through the API server.
PROM_PATH=/api/v1/namespaces/monitoring/services/monitoring-prometheus-server:80/proxy

kubectl() { command kubectl --context "$LAB_CONTEXT" "$@"; }
kind() { go tool -modfile=tools/go.mod kind "$@"; }

need() {
  for tool in "$@"; do
    command -v "$tool" >/dev/null || { echo "lab: $tool is missing: run mise install in the repository" >&2; exit 1; }
  done
}

cluster_up() { kind get clusters 2>/dev/null | grep -cx "$LAB_CLUSTER" >/dev/null; }

require_cluster() {
  cluster_up || { echo "lab: cluster $LAB_CLUSTER is not running: run make lab-up" >&2; exit 1; }
}

# boutique_manifest prints the path of the app's release manifest, downloaded
# once and checked against its pinned checksum.
boutique_manifest() {
  local file=$LAB_CACHE/boutique-$BOUTIQUE_VERSION.yaml sum
  mkdir -p "$LAB_CACHE"
  if [ ! -s "$file" ]; then
    curl -sSfL --retry 3 -o "$file.part" "$BOUTIQUE_URL"
    mv "$file.part" "$file"
  fi
  if command -v sha256sum >/dev/null; then sum=$(sha256sum "$file" | cut -d' ' -f1); else sum=$(shasum -a 256 "$file" | cut -d' ' -f1); fi
  if [ "$sum" != "$BOUTIQUE_SHA256" ]; then
    rm -f "$file"
    echo "lab: the microservices-demo manifest doesn't match its pinned checksum" >&2
    exit 1
  fi
  echo "$file"
}

# deploy_boutique installs the app and its load generator in namespace NS and
# waits until every Deployment is ready.
deploy_boutique() {
  local manifest
  manifest=$(boutique_manifest)
  kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  sed -e "s|image: redis:alpine|image: $REDIS_IMAGE|" \
    -e "/name: USERS/{n;s/value: \"10\"/value: \"$LAB_USERS\"/;}" \
    -e "/name: RATE/{n;s/value: \"1\"/value: \"$LAB_USERS\"/;}" "$manifest" |
    kubectl -n "$NS" apply -f - >/dev/null
  for d in $(kubectl -n "$NS" get deployments -o name); do
    kubectl -n "$NS" rollout status "$d" --timeout=600s >/dev/null
  done
  echo "Online Boutique $BOUTIQUE_VERSION is ready in namespace $NS, with its load generator running."
}

# settle lets the app run under load for LAB_SETTLE (default 5m), so
# Prometheus has a healthy history of each revision before a fault.
settle() {
  local wait=${LAB_SETTLE:-300}
  echo "Letting the app run for ${wait}s, so Prometheus has a healthy history."
  sleep "$wait"
}

# prom_query prints Prometheus's answer to a query, as JSON.
prom_query() {
  kubectl get --raw "$PROM_PATH/api/v1/query?query=$(jq -rn --arg q "$1" '$q|@uri')"
}

# alert_firing reports whether alert $1 is firing about Deployment $2.
alert_firing() {
  local sel="alertstate=\"firing\", namespace=\"$NS\", alertname=\"$1\""
  local n
  n=$(prom_query "ALERTS{$sel, deployment=\"$2\"} or ALERTS{$sel, pod=~\"$2-.*\"}" | jq '.data.result | length')
  [ "$n" -gt 0 ]
}

# wait_for TIMEOUT WHAT COMMAND... runs COMMAND every 10s until it succeeds,
# or fails after TIMEOUT seconds.
wait_for() {
  local timeout=$1 what=$2 start=$SECONDS
  shift 2
  echo "Waiting up to ${timeout}s until $what."
  until "$@"; do
    if [ $((SECONDS - start)) -ge "$timeout" ]; then
      echo "lab: $what didn't happen within ${timeout}s" >&2
      exit 1
    fi
    sleep 10
  done
  echo "Seen after $((SECONDS - start))s: $what."
}

# wait_for_alert ALERT DEPLOYMENT waits until ALERT fires about DEPLOYMENT.
wait_for_alert() {
  wait_for "${LAB_ALERT_TIMEOUT:-900}" "$1 fires about $2" alert_firing "$1" "$2"
}

# logs_show DEPLOYMENT PATTERN reports whether DEPLOYMENT's pods logged
# PATTERN in the last 2 minutes.
logs_show() {
  kubectl -n "$NS" logs "deployment/$1" --since=2m 2>/dev/null | grep -c "$2" >/dev/null
}

# cartservice_checks_redis rolls cartservice out with a liveness probe that
# checks Redis too, a TCP connection to its Service's address from the node,
# and lets it run DEPENDENCY_SETTLE seconds (default 180), healthy, so the
# rollout is history before Redis goes.
cartservice_checks_redis() {
  local ip
  ip=$(kubectl -n "$NS" get service redis-cart -o jsonpath='{.spec.clusterIP}')
  kubectl -n "$NS" patch deployment cartservice --type=json -p "[
    {\"op\": \"replace\", \"path\": \"/spec/template/spec/containers/0/livenessProbe\",
     \"value\": {\"tcpSocket\": {\"host\": \"$ip\", \"port\": 6379}, \"initialDelaySeconds\": 15, \"periodSeconds\": 10, \"timeoutSeconds\": 2, \"failureThreshold\": 3}}
  ]" >/dev/null
  kubectl -n "$NS" rollout status deployment/cartservice --timeout=300s >/dev/null
  echo "Rolled cartservice out with a liveness probe on Redis ($ip:6379)."
  sleep "${DEPENDENCY_SETTLE:-180}"
}

# capture_hint says how to capture the case the fault left.
capture_hint() {
  echo
  echo "Capture it:"
  echo "  make scenario-capture CONTEXT=$LAB_CONTEXT NAMESPACE=$NS DEPLOYMENT=$1 PACK=$2 CASE=$3"
  echo "Then make lab-reset before the next fault."
}
