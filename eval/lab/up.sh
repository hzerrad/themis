#!/usr/bin/env bash
# Brings the fault lab up: a kind cluster, Prometheus with the alerting rules
# Themis ships (as make monitoring-up installs them), and Online Boutique with
# its load generator in namespace boutique. Run it through make lab-up, which
# pins the Prometheus chart.
set -euo pipefail
# shellcheck source=eval/lab/lib.sh
source "$(dirname "$0")/lib.sh"
: "${PROMETHEUS_CHART:?run make lab-up, which pins the Prometheus chart}"
need docker kubectl helm go jq curl

if cluster_up; then
  echo "Cluster $LAB_CLUSTER is already running."
else
  kind create cluster --name "$LAB_CLUSTER" --config "$LAB_DIR/kind.yaml" --wait 120s
fi

helm --kube-context "$LAB_CONTEXT" upgrade --install monitoring oci://ghcr.io/prometheus-community/charts/prometheus \
  --version "$PROMETHEUS_CHART" -n monitoring --create-namespace \
  -f scripts/dev/monitoring/values.yaml -f scripts/dev/monitoring/rules.yaml --wait --timeout 5m >/dev/null
echo "Prometheus, kube-state-metrics and Alertmanager are ready in namespace monitoring."

deploy_boutique
settle
echo "The lab is up. Break something: make lab-fault FAULT=<name>, with a name from eval/lab/faults."
