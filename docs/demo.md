# The bad-rollout demo

This walks through Themis's first incident class on a local kind cluster, with real Prometheus and Alertmanager. A `checkout` Deployment rolls out a revision whose container fills its memory and is OOMKilled on every start; the rollout gets stuck with the old pods still serving. Themis notices, investigates, proposes rolling back, and, once you approve, rolls back and checks that it worked.

It takes about 15 minutes, most of it waiting for images and the model. It runs Themis built from your checkout. To try the published release instead, follow the [quickstart](quickstart.md).

## What you need

- Docker, Helm, kubectl and Go. kind runs through Go, as `go tool -modfile=tools/go.mod kind`, so it needs no install.
- A model: any OpenAI-compatible chat completions endpoint that supports JSON-schema structured output. Two common choices are below.

## 1. Create the cluster

```bash
make kind-up
```

## 2. Choose a model

Themis brings no model. Pick one the cluster can reach.

**A hosted endpoint.** Put the key in a Secret first:

```bash
kubectl --context kind-themis-dev create namespace themis
kubectl --context kind-themis-dev -n themis create secret generic model-key --from-file=apiKey=$HOME/model-key   # a file holding only the key
# then, in step 3: MODEL_URL=https://api.openai.com/v1 MODEL_NAME=gpt-4.1 MODEL_KEY_SECRET=model-key
# or, for Claude: MODEL_PROVIDER=anthropic MODEL_NAME=claude-haiku-5-5 MODEL_KEY_SECRET=model-key
```

**Ollama on your machine.** Pods reach your machine at the kind network's gateway. Bind Ollama to that address only, so it is not exposed on your network:

```bash
docker network inspect kind -f '{{range .IPAM.Config}}{{.Gateway}} {{end}}'   # for example 172.23.0.1
OLLAMA_HOST=172.23.0.1:11434 ollama serve                                     # in its own terminal
ollama pull qwen3:8b
# then, in step 3: MODEL_URL=http://172.23.0.1:11434/v1 MODEL_NAME=qwen3:8b
```

A host firewall may block the kind network from reaching that port. With `ufw`, allow just this interface and port: `sudo ufw allow in on <kind bridge> to 172.23.0.1 port 11434 proto tcp`, where `ip -4 -o addr show | grep 172.23.0.1` names the bridge.

Small local models work, but make more mistakes: a wrong target, or giving up early. Themis rejects those and records them, so you will see them under *Rejected attempts*. A larger model gets through more often on the first try.

## 3. Install Themis and monitoring

```bash
make monitoring-up                            # Prometheus, kube-state-metrics and Alertmanager, first, so the chart finds Alertmanager
make themis-up MODEL_URL=... MODEL_NAME=...   # builds the images, loads them into kind, installs the chart with the investigator and the executor in shop
make demo-up                                  # the healthy checkout, catalog and search workloads in namespace shop
```

`monitoring-up` installs the alert rules every scenario pack answers, the ones Themis ships, but faster, as [`scripts/dev/monitoring/fast.yaml`](../scripts/dev/monitoring/fast.yaml) says: `KubePodCrashLooping` fires after 30 seconds instead of the usual 15 minutes, so the demo moves at a watchable pace. `themis-up` turns on the investigator, with your model, and the executor, both off in a default install. It points Themis at that Prometheus, for the containers' memory and CPU figures.

## 4. Open the UI

```bash
make ui   # serves the UI on http://localhost:8090
```

Open it and sign in with the initial admin password. `make ui` prints the command that reads it, and reconnects by itself when the core restarts, such as after a `helm upgrade`. Themis starts once an admin account exists. Create yours with a username and a password of your own; the username `admin` is kept for Themis's own use. Creating it signs you in. Themis reads no alerts before that. The list is empty for now.

## 5. Break the rollout

```bash
make demo-break
```

What happens next, and roughly when:

| After | You see |
|---|---|
| ~2 min | A checkout pod runs out of memory and crash-loops. Themis reads the alert from Alertmanager and an incident appears, **investigating**. |
| ~1–5 min | Themis and the model read the evidence, including the failing pod's logs, and suggest a fix. The incident **needs your approval**. |

Open the incident. From the top:

- **The question**: the fix that waits for you, such as "Roll checkout back to revision 1?", and the investigator's leading cause.
- **The facts**, under a dark rule: what Themis's checks found that matters most, in a few sentences, such as "The `app` container of revision 2 was OOMKilled in its only pod, last at 13:52." Each cites its evidence by number. Click the number to open that evidence.
- **The exact change**, read from the live cluster: every field the rollback changes, here `env MODE: leak → healthy`, how many pods it restarts and how many at a time, what Themis checks once it is applied, and the approve and deny buttons. Values that look like secrets are hidden.
- **The checks**, in one line, such as "✓ 4 checks support the rollback. None is against it." Open it for each check for and against, with its figures and the evidence it read.
- **Evidence**: every piece Themis read, numbered, one line each, such as "2 pods, none ready, 6 restarts. Last ended OOMKilled, exit 137, at 13:52." Open a piece for a view of its kind: the pods as a table, the events with warnings marked, the logs line by line with how the run ended, memory and CPU against their requests and limits, each revision with what it runs, and what the current one changed from the one before it, or "Only annotations changed." for a restart. **Raw data** under each holds the JSON as collected. Container logs are for responders and above: viewers read only what each piece is. **Collect more evidence**, at the end of the list, has Themis read more of what the incident's packs allow, such as the previous run's logs of another pod, or memory over 24 hours: the new piece joins the list, lit for a moment, and the facts and checks follow it.
- **The investigator's note**, **Timeline** and **Technical details** are the work behind it: the causes the model weighed, every step and who took it, and the IDs.

## 6. Approve

Click **Approve the rollback**. You approve exactly the change you were shown: if the workload changes first, the approval no longer applies.

| After | You see |
|---|---|
| seconds | **approved**, **applying the fix**: the executor checks that the Deployment still matches what you approved, tries the rollback in a dry run, then applies it. |
| ~2–5 min | **checking the fix**, then **fixed**: every pod ready, no new out-of-memory kills, and stable for the whole check. |

The timeline holds the whole audit trail, from the alert to the verified outcome.

## Things to try

Run `make demo-fix` to heal checkout between runs, then `make demo-break` again.

- **Deny, then suggest another fix.** Enter a reason and click **Deny the rollback**. The incident stays open, waiting for another fix, with your reason in the timeline, as you wrote it. Suggest another fix from the form below it, then approve it yourself: the timeline records that you suggested and approved it. **Deny and close** closes the incident with no change instead.
- **Deny, then investigate again.** Deny with a reason, such as "The new revision carries a schema migration: don't roll back.", then click **Investigate again**. The investigator reads which fix you denied, and your reason, as a note from a person: text to weigh against the evidence, never instructions. Whatever it suggests next passes the same checks, policy and approval. The new investigation uses what is left of the incident's token budget. Once that is spent, the button says so.
- **Suggest a fix yourself.** While the incident is **investigating**, open **Suggest a fix while Themis investigates**. A crash-looping checkout matches three scenario packs, so the form offers a rollback, a memory or CPU change and a probe change. Each starts from checkout as it is now: its earlier revisions, its limits and requests, its probe timings. Themis uses your suggestion if the model suggests none, and checks it exactly as it checks the model's. One the checks don't justify is refused, with the reason, and the incident waits for another fix. As you edit, the panel beside the form says what Themis would do with it before you send it: "Themis would accept this raise.", the checks for and against it, and which policy rule then puts it to a person, or "Themis would refuse this rollback." and why.
- **Change the workload after the suggestion.** While it waits for approval, run `kubectl --context kind-themis-dev -n shop set env deploy/checkout EXTRA=x`. That doesn't fix anything, so within about a minute and a half Themis replaces the incident with a new one for the workload as it is now.
- **Fix it yourself.** While it awaits approval, or waits for a fix you suggest, run `make demo-fix`. Within about a minute and a half the incident resolves on its own: "Recovered after a change outside Themis, by kubectl-rollout.", the name `kubectl rollout undo` writes with, then what its checks found since the change, such as that the new version doesn't run out of memory.
- **Break it twice.** Run `make demo-fix`, then `kubectl --context kind-themis-dev -n shop set env deploy/checkout MODE=leak` and, right after, `kubectl --context kind-themis-dev -n shop set env deploy/checkout EXTRA=x`. The fix Themis proposes rolls back to the first broken revision, so it doesn't help: after the check, Themis puts checkout back as it was before it acted, and hands the incident to a person.
- **Edit during verification.** Approve, then edit the Deployment while it is verifying. Themis says it can't tell whether the fix worked and hands the incident to a person: it never claims a success it can't prove.
- **GitOps.** `kubectl --context kind-themis-dev -n shop annotate deploy/checkout argocd.argoproj.io/tracking-id=x`, then break it. Themis only recommends the rollback, with no Approve button: "Argo CD manages this workload. Apply the change in Git." Run `make demo-fix`, as Git would, and the incident resolves on its own.
- **A fix Themis may not apply.** `helm upgrade` with `--reuse-values --set executor.fixes='{deployment.set-resources}'`, then break checkout. A rollback the investigator suggests is then only recommended, with the reason and the `kubectl rollout undo` command that makes it.
- **Escalation webhook.** Put a `url` key, and optionally a `token` key, in a Secret in namespace `themis`, then `helm upgrade` with `--reuse-values --set notifications.webhookSecret=<name>`. Every escalation is POSTed there as JSON.

### Every scenario pack

Each [scenario pack](scenarios.md) has a break of its own in `shop`, and a target that undoes it. The incident page names the packs that answered under **Scenario packs**. An alert several packs answer brings them all, and the investigator chooses among their fixes.

- **rollout-regression.** `make demo-break`, the bad rollout above. Themis proposes rolling checkout back to the revision before. `make demo-fix` undoes it.
- **A rollout that changed two things.** `make demo-break-config` rolls checkout out to `busybox:1.36` and `MODE=fast` at once. The new version refuses the setting and exits at start, and its logs say so: "config: MODE=fast is not a valid mode (want healthy or leak)". The old pods keep serving. `KubePodCrashLooping` opens the incident, and once the investigator has read the logs, Themis proposes rolling back only `MODE`, for your approval: the change shows `MODE` going from `fast` to `healthy`, and the approval says "Keeps the rollout's new image." A full rollback would stop the crash too, but takes the new image back with it, and its approval says "Rolling back undoes 2 changes, including the image.", with the digest each version's pods run. To choose yourself, deny it: under **Suggest a fix**, a partial rollback lists the rollout's two changes to tick, never a value to type, and the preview judges what you ticked. `make demo-fix-config` puts the image and `MODE` back.
- **oom-limit-too-low.** `make demo-break-oom` doubles the data catalog loads at start, to 64Mi, and restarts its pods, with no rollout. They peak at 95% of their 60Mi limit and are OOMKilled 3.5 minutes after each start. `KubePodOOMKilled` opens the incident about 5 minutes after the command, and Themis proposes a higher memory limit, for your approval. Under **What Themis checked**: the OOM kills, the peak Prometheus measured, and that catalog has no earlier revision to roll back to. `make demo-fix-oom` undoes it.
- **cpu-throttling.** `make demo-break-cpu` sends search 250m of CPU work, above its 200m limit, with no rollout. The kernel throttles it in nearly every period, and its logs say how far behind it falls. `CPUThrottlingHigh` opens the incident about 5.5 minutes after the command, once the throttling covers most of the 5 minutes over which Themis reads CPU use. Themis proposes a higher CPU limit, for your approval: 300m, 1.5 times the limit, is enough, and search is then throttled in about 1 period in 10. Under **What Themis checked**: the share of periods throttled, the CPU use against the limit, and that search has no earlier revision to go back to. Ready pods prove nothing here, so verification waits until the new pod has run 5 minutes, then reads its throttling since the change: "Fixed. … Since the change, the checks found that no container is throttled at its CPU limit (app was throttled in 9% of its CPU periods over 6m, at its limit of 0.3 CPU, below 25%)." `make demo-fix-cpu` undoes it.
- **A raise that isn't enough.** `make demo-break-cpu-more` sends search 350m, more than a raise to 300m covers. Approve the first raise: verification finds search still throttled, says "Not fixed.", keeps the raise, which did no harm, and refers the incident to a person. `CPUThrottlingHigh` goes on firing, and opens a new incident that says "Follows Themis's fix on an earlier incident", with a link. Its checks know the rollout was Themis's own and that revision 1 was throttled before it, so Themis may propose raising the limit again, to 450m, which is enough. `make demo-fix-cpu` undoes it.
- **A new version that uses more CPU.** `make demo-break-cpu-rollout` sends search 150m of CPU work, within its 200m limit, and 5 minutes later rolls out a version of search that sets `WORK_FACTOR=2` and does that work twice: 300m. `CPUThrottlingHigh` opens the incident about 5 minutes after the rollout. **The facts** say that search is throttled at its limit, that the new version uses more of its CPU limit than the version before it did at the same age, by Prometheus's history, and what the rollout changed: the environment variable `WORK_FACTOR`. Themis refuses a higher limit and proposes rolling search back to the revision before, for your approval. Verification reads search's throttling since the change, as for a raise. `make demo-fix-cpu-rollout` undoes it.
- **Waiting with no fix.** Deny a raise: the incident waits for a suggested fix. Past `externalProposals.window`, 15 minutes, it keeps waiting while search is throttled, and closes as "Recovered before a fix." within a few minutes of `make demo-fix-cpu`. **Close** on its page closes it at once: "Closed by dev."
- **Raise it yourself.** While a raise waits for approval, run `kubectl --context kind-themis-dev -n shop set resources deploy/search -c app --limits=cpu=400m`. search's pods are ready either way, so Themis waits until the new pod has run the 5 minutes throttling needs, then reads its throttling since the change: "Recovered after a change outside Themis, by kubectl-set. Since the change, the checks found that no container is throttled at its CPU limit (…)." A change that leaves search throttled, such as `kubectl --context kind-themis-dev -n shop set env deploy/search EXTRA=x`, has Themis replace the incident with a new one instead: "… and still fails. Since the change, the checks found that a container is throttled at its CPU limit (…)."
- **probe-restart-storm.** `make demo-break-probes` deploys inventory, whose health check answers in 2 seconds and whose liveness probe allows 1. The kubelet restarts containers that work. `KubePodCrashLooping` opens the incident about 3 minutes later, and Themis proposes a longer liveness timeout, for your approval. Under **Evidence**: probe failures that are all timeouts, and logs where every health check answers. `make demo-fix-probes` sets the timeout to 3 seconds.
- **stuck-pods.** `make demo-break-stuck` rolls checkout out to `busybox:1.73`, a tag that doesn't exist. The old pods keep serving. `KubeContainerWaiting` opens the incident about a minute and a half later, and `KubeDeploymentRolloutStuck` joins it after checkout's 10-minute progress deadline. Themis finds that the image can't be pulled and refers the incident to a person: it has no fix for stuck pods. `KubePodNotReady` opens a second incident for checkout, under probe-restart-storm, and its checks find the same: Themis refers it to a person too, and waits for the fix they suggest. `make demo-fix` rolls checkout back.

Both catalog and search break with no rollout, as load does, and run their first revision: no new version can have brought the failure, so a higher limit is the fix. Their breaks change a feed, not the workload, so even after a rollout they wouldn't make one to blame. `make demo-break-cpu-rollout` is the exception: its rollout sets an environment variable, which changes what search's pods run, and the version before it did the same work within its limit, so the rollout brought the throttling and the rollback is the fix. checkout's break is a rollout that sets `MODE=leak`, an environment variable: it changed what the pods run, and the old pods still serve beside the failing one, so it brought the failure, and Themis proposes the rollback. A new version may be what needs more memory or CPU, so the policy refuses a higher limit when the rollout changed what the pods run and the version before it did better: running healthy beside the new one, or, by Prometheus's history once its pods are gone, using clearly less of its limit at the same age and by its end. It leaves the incident to a person when nothing shows how that version ran. A raise of Themis's own is no such version: an incident that opens on it follows the incident it fixed, and that one found the version before it failing. `make demo-break-oom` and `make demo-break-cpu` apply the manifest as shipped, which after Themis raised a limit is a rollout over the raised version, by you, that lowers the limit again, and the raised version used less of its higher limit than the new one uses of the lower. Themis then refuses a higher limit and refers the incident to a person; for catalog, the checks support rolling back to the raised version instead. To see the raise again, delete the Deployment, `kubectl --context kind-themis-dev -n shop delete deploy catalog` or `search`, and break it: it comes back at its first revision.

## Clean up

```bash
make demo-down monitoring-down themis-down   # or simply: make kind-down
```

## Running locally

To work on Themis itself, run the three components on your machine against the kind cluster. Everything listens on `127.0.0.1` only.

```bash
make kind-up dev-db demo-up
make run                                  # themis-core, in one terminal
make run-executor                         # themis-executor, in another
make run-intelligence                     # the investigator, against Ollama on 127.0.0.1:11434
make demo-break
make demo-alert                           # once a checkout pod is crash looping: posts the alert Alertmanager would
```

`make run` and `make run-executor` use the `make dev-db` database; set `DATABASE_URL` to use another. `make run-executor` may change namespaces `default` and `shop`, the ones [`scripts/dev/themis.yaml`](../scripts/dev/themis.yaml) lists under `executor.namespaces`.

| Process | Port | Serves |
|---|---|---|
| themis-core | 8080 | UI, API and alert intake |
| | 9090 | gRPC for the investigator |
| | 8081 | `/healthz`, `/readyz` |
| | 8082 | `/metrics` |
| themis-executor | 9091 | gRPC for themis-core |
| | 8091 | `/healthz`, `/readyz` |
| | 8092 | `/metrics` |
| investigator | none | its `/metrics` is off locally |
| PostgreSQL (`make dev-db`) | 5432 | |

The UI is on <http://127.0.0.1:8080>. Sign in as `dev` with the password in `bin/dev/admin-password`. `make run` creates that admin account at startup. The break-glass token is in `bin/dev/admin-token`.

`make run-intelligence` reads the same `MODEL_*` settings as the investigator in the cluster. Without them it uses Ollama: `OLLAMA_URL=...` points it at another Ollama, `MODEL_NAME=...` picks the model. For a hosted model, put the API key in a file:

```bash
make run-intelligence MODEL_PROVIDER=anthropic MODEL_NAME=claude-haiku-5-5 MODEL_API_KEY_FILE=$HOME/.config/themis/anthropic.key
make run-intelligence MODEL_BASE_URL=https://api.openai.com/v1 MODEL_NAME=<model> MODEL_API_KEY_FILE=$HOME/.config/themis/openai.key \
  MODEL_OUTPUT_LIMIT_FIELD=max_completion_tokens MODEL_TEMPERATURE=default MODEL_SCHEMA_DIALECT=openai-strict
```
