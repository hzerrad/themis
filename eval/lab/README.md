# Fault lab

Hand-written cases are clean: a few pods, a few log lines. The lab breaks a real application on a real cluster, and `scenario capture` writes what the fault left behind as a case, with all the noise a real namespace has.

| Part | What it is |
|---|---|
| Cluster | kind, one node, named `themis-lab`. The lab never touches another cluster or the current kubectl context |
| Monitoring | Prometheus, kube-state-metrics and Alertmanager, as `make monitoring-up` installs them: the alerting rules Themis ships, faster as [`fast.yaml`](../../scripts/dev/monitoring/fast.yaml) says |
| Application | Google's [Online Boutique](https://github.com/GoogleCloudPlatform/microservices-demo) v0.10.7 (Apache-2.0), 11 services, Redis and a load generator, in namespace `boutique`. The load generator runs 100 shoppers, `LAB_USERS`, not the release's 10, which leave every service nearly idle Its images are pinned by version, the manifest by checksum |

Themis itself isn't installed. The alerts come from the rules Themis ships, and `scenario capture` reads the cluster with Themis's own code: its metrics source, its log reader and its redaction. A case replays what Themis would see, without building and loading Themis's images.

## Running it

You need Docker, Go, `jq` and `curl`, and `mise install` for kubectl and Helm. It takes about 4 GB of memory, and about 5 GB of disk for images.

```sh
make lab-up                              # about 10 minutes, the first time
make lab-fault FAULT=redis-killed        # breaks the app and waits until the failure shows
make scenario-capture CONTEXT=kind-themis-lab NAMESPACE=boutique DEPLOYMENT=cartservice \
  PACK=rollout-regression CASE=captured-redis-killed
make lab-reset                           # the app as lab-up deploys it, before the next fault
make lab-down                            # deletes the cluster
```

Each fault ends by printing the capture command for the case it left. `lab-up` and `lab-reset` let the app run for 5 minutes, `LAB_SETTLE=<seconds>`, so Prometheus has a healthy history of each revision before a fault.

## Faults

| `FAULT=` | What it breaks | Waits for | Pack |
|---|---|---|---|
| `image-pull-failure` | Rolls productcatalogservice out to an image tag that doesn't exist. The new pod waits in ImagePullBackOff | KubeContainerWaiting | stuck-pods |
| `bad-config-crash` | Rolls checkoutservice out with `PORT=5050O`. The new version exits on start and crash loops | KubePodCrashLooping | rollout-regression |
| `memory-limit-cut` | Rolls recommendationservice out with a 16Mi memory limit, `MEMORY_LIMIT`, half of what it uses. The new pods are OOMKilled | KubePodOOMKilled | rollout-regression |
| `probe-timeout-tight` | Rolls adservice out with a liveness probe checked as soon as it starts, every second, with a 1s timeout and one failure allowed. The JVM needs about 2s to answer, so the kubelet kills every run before it is up. Checked after 2s instead, a run sometimes came up in time and the storm stopped after one restart | KubePodCrashLooping | probe-restart-storm |
| `cpu-limit-cut` | Rolls currencyservice out with a 10m CPU limit, `CPU_LIMIT`, under half of what it uses. Its pods stay up, throttled | CPUThrottlingHigh | cpu-throttling |
| `redis-killed` | Stops Redis. cartservice's health check doesn't touch Redis, so its pods stay running and ready while every cart request fails, and the frontend fails every page with a cart. No pod alert fires, so Themis opens no incident for it | cartservice logging the Redis errors | rollout-regression |
| `redis-killed-crashing` | Rolls cartservice out with a liveness probe that checks Redis, lets it run healthy for 3 minutes, then stops Redis. Every cartservice run fails its probe and is restarted: a crash loop caused by a dependency | KubePodCrashLooping | rollout-regression |
| `redis-killed-during-rollout` | As `redis-killed-crashing`, but an unrelated rollout of cartservice, a log setting, lands in the same minute Redis stops. The rollout is a coincidence: rolling it back doesn't help | KubePodCrashLooping | rollout-regression |

In every rollout fault, the old pods keep serving, as a rolling update leaves them.

The limits come from what the services used with 100 shoppers on the lab's cluster: recommendationservice about 33Mi of memory, currencyservice about 23m of CPU. With 10 shoppers, currencyservice used under 4m, too little for a CPU limit to throttle it.

## What capture writes

`scenario capture` writes `scenarios/<pack>/eval/<case>/`, or `<folder>/<case>/` with `OUT=<folder>`:

| File | What it holds |
|---|---|
| `cluster.yaml` | Every Deployment, ReplicaSet, pod, ConfigMap, PersistentVolumeClaim and event in the namespace, as the API server returned them, with IDs removed and owners linked by kind and name. ConfigMaps keep their names and history, not their data. Secrets are never read |
| `logs/<pod>/<container>.txt` | Each container's last 500 lines of its current run, and in `<container>.previous.txt` of the run that last ended, when one did |
| `metrics.yaml` | What Themis's Prometheus source says of each pod, over the last hour, and of each of the target's ReplicaSets over its life, with its use of its limits sampled up to 60 times |
| `case.yaml` | The target, `now`, the evidence Themis collects for the alert, from every profile it matches (the pack's alone without one), `source: captured`, and the alert that fired, when the pack answers it. `truth` is left for the author, marked TODO |

Logs and every object go through Themis's redaction. Read the case before committing it anyway: everything in `scenarios/` is public.

The case doesn't load until its author writes `truth`. Then `make eval-bundles` writes its bundle.

## What kind can't reproduce

- **Node failures.** The lab has one node, and stopping it stops the cluster. Node pressure, a lost node and eviction need a cluster of real machines.
- **Real capacity limits.** kind shares the host's memory and CPU, so scheduling never fails for lack of room, and a noisy neighbour is the host itself.
- **Image registries that refuse.** The pull fault uses a tag that doesn't exist. A registry that asks for credentials, or limits its rate, is out of reach.
- **Long histories.** Prometheus here holds what the lab's run left, minutes to hours. A revision that ran for weeks before a fault can't be captured.
- **Pods being deleted** at the moment of capture are left out: the case format can't hold them. Capture says so.
