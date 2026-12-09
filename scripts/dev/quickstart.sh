#!/usr/bin/env bash
# make quickstart: Themis on a single-node kind cluster, in one step. It
# creates the cluster, installs Prometheus and Alertmanager, deploys the
# sample checkout workload in namespace shop, puts the model's key in a
# Secret, and installs Themis with the investigator and fixes on.
#
#   MODEL_PROVIDER  anthropic or openai
#   MODEL           the model, by default claude-haiku-5-5 or gpt-4.1
#   MODEL_KEY_FILE  a file holding the model's API key, which is never shown.
#                   Without one, Themis is installed without the investigator.
#   CHART           published, the release in the docs (the default), or
#                   local: the chart in this checkout, with images built from it
#   CHART_VERSION   the published chart's version
#
# Every command names the kind context: the current kubectl context, which may
# be a real cluster, is never touched.
set -euo pipefail

cd "$(dirname "$0")/../.."
cluster=${KIND_CLUSTER:-themis-dev}
ctx=kind-$cluster
kind=(go tool -modfile=tools/go.mod kind)
k=(kubectl --context "$ctx")
chart=${CHART:-published}
version=${CHART_VERSION:-0.1.0-alpha3}
provider=${MODEL_PROVIDER:-}
model=${MODEL:-}
key=${MODEL_KEY_FILE:-}
key=${key/#\~/$HOME}
values=scripts/dev/quickstart
started=$SECONDS

say() { printf '\n== %s\n' "$*"; }
die() { printf '%s\n' "$*" >&2; exit 1; }

# Everything is checked before anything is made.
for tool in docker go helm kubectl; do
  command -v "$tool" >/dev/null || die "$tool is needed and isn't installed."
done
docker info >/dev/null 2>&1 || die "Docker isn't running. Start it, then run make quickstart again."
case "$chart" in
  published | local) ;;
  *) die "CHART must be published or local, not $chart." ;;
esac
if [ -n "$key" ]; then
  case "$provider" in
    anthropic | openai) ;;
    *) die "Set MODEL_PROVIDER=anthropic or MODEL_PROVIDER=openai, for the key in $key." ;;
  esac
  [ -r "$key" ] || die "Can't read MODEL_KEY_FILE $key."
  [ -s "$key" ] || die "MODEL_KEY_FILE $key is empty."
elif [ -n "$provider$model" ]; then
  echo "MODEL_KEY_FILE isn't set: installing without the investigator. Give the file that holds the model's API key to turn it on." >&2
fi

if "${kind[@]}" get clusters 2>/dev/null | grep -qx "$cluster"; then
  say "Using the kind cluster $cluster, which exists already"
else
  say "Creating the kind cluster $cluster, with one node"
  "${kind[@]}" create cluster --name "$cluster" --wait 2m
fi

say "Installing Prometheus and Alertmanager, in namespace monitoring"
make -s monitoring-up KIND_CLUSTER="$cluster" >/dev/null

# Themis gets its access in each namespace it watches at install, so shop,
# which this file makes, comes first.
say "Deploying the sample workload, checkout, in namespace shop"
"${k[@]}" apply -f scripts/dev/demo/checkout.yaml >/dev/null
"${k[@]}" -n shop rollout status deployment/checkout --timeout=180s

install=(-f "$values/kind.yaml")
if [ -n "$key" ]; then
  say "Putting the model's key in Secret model-key, in namespace themis"
  "${k[@]}" create namespace themis --dry-run=client -o yaml | "${k[@]}" apply -f - >/dev/null
  # Through a pipe, so the key is in no command line and nothing prints it.
  "${k[@]}" -n themis create secret generic model-key --from-file=apiKey="$key" --dry-run=client -o yaml |
    "${k[@]}" apply -f - >/dev/null
  install+=(-f "$values/kind-$provider.yaml")
  [ -z "$model" ] || install+=(--set-string "investigator.model.name=$model")
fi

if [ "$chart" = local ]; then
  say "Building the images and loading them into kind"
  make -s kind-load KIND_CLUSTER="$cluster" >/dev/null
  source=(deploy/helm/themis --set image.repository= --set image.tag=dev --set image.pullPolicy=IfNotPresent)
else
  source=(oci://ghcr.io/hzerrad/charts/themis --version "$version")
fi

say "Installing Themis, in namespace themis"
helm --kube-context "$ctx" upgrade --install themis "${source[@]}" -n themis --create-namespace \
  "${install[@]}" --wait --timeout 5m

password=$("${k[@]}" -n themis get secret themis-initial-admin -o jsonpath='{.data.password}' | base64 -d)
if [ -n "$key" ]; then
  with="investigating with ${model:-its default model} ($provider), and applying the fixes you approve"
else
  with="without the investigator, as no MODEL_KEY_FILE was given: you suggest each fix yourself"
fi
cat <<EOF

Themis is running on kind-$cluster, watching namespace shop, $with.
That took $(((SECONDS - started) / 60)) min $(((SECONDS - started) % 60)) s.

Next:
  1. make ui
     Serves Themis on http://localhost:8090. Leave it running.
  2. Sign in with the initial admin password, $password
     Then create your admin account, with any username but admin, which
     Themis keeps for itself.
  3. In another terminal: make demo-break
     About two minutes later, an incident about checkout appears.

make kind-down deletes the cluster and everything on it.
EOF
