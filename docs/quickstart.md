# Quickstart

Try Themis in about 10 minutes, on a local kind cluster or on a cluster of your own. You install it, enroll one namespace, send it alerts, watch it find a bad rollout, and approve the rollback it suggests.

Themis is turned on in steps, each with its own Helm values:

| Step | Helm values | Evidence sent outside the cluster | Changes to workloads |
|---|---|---|---|
| Read-only (default) | None | None | None |
| Investigator | `investigator.enabled=true`, and the model in `investigator.model` | To the model. A model in the cluster keeps it there | None |
| Fixes | `executor.enabled=true`, and the namespaces it may change in `executor.namespaces` | None, unless the investigator is on | Each fix after a person approves it, only in those namespaces. Putting back one that made things worse needs no approval by default |

Each numbered step below has a **kind** path and a **your cluster** path. Both install the published chart, `oci://ghcr.io/hzerrad/charts/themis` version `0.1.0-alpha3`. On kind, one command installs Themis with the investigator and fixes on, so you see the whole loop. The kind path uses the repository's `make` targets; for more detail on it, see [the demo](demo.md). On your cluster, Themis starts read-only, and steps 5 and 6 add the investigator, then fixes.

Themis runs in **guarded** mode: it applies no fix until a person approves the exact change. Putting back what Themis changed, after a fix that made things worse, needs no approval unless a policy rule asks for one.

## What you need

- Helm and kubectl.
- For kind: Docker, Go, and a clone of this repository at the release, for its `make` targets: `git clone --branch v0.1.0-alpha3 https://github.com/hzerrad/themis`. kind runs through Go, as `go tool -modfile=tools/go.mod kind`, so it needs no install. The chart and its images are published, for amd64 and arm64, so there's nothing to build.
- For the investigator, a model: any OpenAI-compatible chat completions endpoint with JSON-schema structured output, such as OpenAI, OpenRouter, Ollama or vLLM, or Claude through Anthropic's API. You can also set it on the Setup page once the investigator is on. Without one, you suggest fixes yourself or through HolmesGPT.
- For your cluster: Kubernetes 1.35 or later, able to pull from `ghcr.io`, and Prometheus with Alertmanager. No clone.

## 1. Install Themis

**kind:** put the model's API key in a file of its own, then run:

```bash
make quickstart MODEL_PROVIDER=anthropic MODEL_KEY_FILE=~/anthropic-key
```

It takes a few minutes, and ends with the initial admin password and what to do next. The key is read from the file, and never shown; a newline at its end is fine. `MODEL_PROVIDER=openai` uses OpenAI instead. The model is `claude-haiku-5-5`, or `gpt-4.1` for OpenAI, unless you set `MODEL`, such as `MODEL=claude-sonnet-5-5`. Without `MODEL_KEY_FILE`, Themis is installed without the investigator, and says so.

What it does, in order:

1. Creates a kind cluster named `themis-dev`, with one node.
2. Installs Prometheus, kube-state-metrics and Alertmanager, with `make monitoring-up`. Their alerting rules fire sooner than usual: `KubePodCrashLooping` after 30 seconds instead of 15 minutes.
3. Deploys the sample workload, a Deployment named `checkout` in namespace `shop`, with `kubectl apply -f scripts/dev/demo/checkout.yaml`. Themis gets its access in each namespace it watches at install, so `shop` comes first.
4. Puts the key in Secret `model-key`, in namespace `themis`, as `kubectl create secret generic model-key --from-file=apiKey=<your file>` does.
5. Installs the chart with the investigator and fixes on, watching `shop`, and reading the containers' memory and CPU figures from that Prometheus:

   ```bash
   helm --kube-context kind-themis-dev upgrade --install themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 \
     -n themis --create-namespace \
     -f scripts/dev/quickstart/kind.yaml -f scripts/dev/quickstart/kind-anthropic.yaml --wait
   ```

[`scripts/dev/quickstart/`](../scripts/dev/quickstart) holds those values files; the model values are explained in [step 5](#5-add-the-investigator). `make quickstart` runs every command against the kind cluster's context, never your current one. Run it again to install again, on the same cluster.

**Your cluster:** deploy the sample workload, a Deployment named `checkout` with a revision that runs out of memory. It creates namespace `shop`, which Themis watches, and must find at install:

```bash
kubectl apply -f https://raw.githubusercontent.com/hzerrad/themis/v0.1.0-alpha3/scripts/dev/demo/checkout.yaml
kubectl -n shop rollout status deployment/checkout
```

Then install the chart. It installs read-only:

```bash
helm install themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 \
  -n themis --create-namespace \
  --set enrolledNamespaces='{shop}' \
  --wait
```

`helm install` prints what it found in the cluster: the Alertmanager Themis reads alerts from, the Prometheus it reads containers' memory and CPU from, and, with the Prometheus Operator, the alerting rules it installed. Step 3 says more.

| Value | What it does |
|---|---|
| `enrolledNamespaces` | The namespaces Themis watches. It gets a read-only Role in each, and nothing else. |
| `investigator.enabled` | Installs the investigator, which sends the evidence to the model in `investigator.model`. Off, each incident waits for a fix suggested by a person or a tool such as HolmesGPT. |
| `executor.enabled` | Installs the only part that can change workloads. Off, Themis applies no fix. |
| `executor.namespaces` | The namespaces the executor may change, each also enrolled. Required with the executor: it gets a Role in each, and in no other. `executor.fixes` can also limit which fixes it applies. |

The chart installs the images of its own version, `v0.1.0-alpha3`, from `ghcr.io/hzerrad`, signed. The bundled PostgreSQL is for trying Themis. For anything longer, set `database.existingSecret` to a Secret with a `DATABASE_URL` key. All values are in the [chart README](../deploy/helm/themis/README.md#values).

## 2. Enroll a namespace

Themis only looks at enrolled namespaces. Both paths above enrolled `shop`, where the sample workload runs, and on kind let the executor change it. The chart's built-in profile handles the incident it makes: a Deployment whose new pods crash or run out of memory after a rollout, fixed by rolling back. Its policy requires a person's approval for every rollback Themis proposes. On kind, `make demo-up` adds the workloads of the other scenario packs, catalog and search, as [the demo](demo.md) shows.

To watch another namespace, create it if it doesn't exist yet, change `enrolledNamespaces`, and `executor.namespaces` where the executor is on, and upgrade. On kind, add `--kube-context kind-themis-dev`:

```bash
helm upgrade themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 -n themis --reuse-values \
  --set enrolledNamespaces='{payments}' --set executor.namespaces='{payments}'
```

## 3. Connect Alertmanager

Nothing to do when Alertmanager runs in the cluster. The chart found it at install, and Themis starts in poll mode: it reads Alertmanager's active alerts every 15 seconds. `helm install` printed the address it reads, and the **Setup** page shows it, with a **Test** button. **Status** then says "Themis reads alerts from Alertmanager at http://alertmanager-operated.monitoring:9093. Last read 12 s ago."

When the chart found none, as under Argo CD or Flux, which don't let it look, or when Alertmanager runs elsewhere, set its address on the **Setup** page, or install with `--set alerting.alertmanager.address=http://alertmanager-operated.monitoring:9093`. For an Alertmanager several clusters share, add `--set 'alerting.alertmanager.matchers={cluster="prod-eu"}'` to read only this cluster's alerts.

With the usual kube-prometheus rules, `KubePodCrashLooping` fires after 15 minutes, and kube-prometheus-stack has no `KubePodOOMKilled`. With the Prometheus Operator, the chart installs a PrometheusRule with the rules the usual stacks lack, such as `KubePodOOMKilled`, which fires a minute after a container runs out of memory, and labels it so your Prometheus picks it up. Their alerts reach your Alertmanager's receivers too; `--set alerting.rules.install=false` leaves them out. Without the operator, the Setup page says which of the alerts Themis answers your Prometheus lacks, with their rules to copy.

The chart also found Prometheus, and Themis reads the containers' memory and CPU figures, such as peaks and throttling, from it. When it found none, or found the wrong one, set `metrics.prometheus.address`.

To have Alertmanager send alerts to Themis instead, choose **Have Alertmanager send alerts instead** on the Setup page, which then shows the steps. More in [Connecting your Alertmanager](configuration.md#connecting-your-alertmanager).

## 4. See an incident

Open the UI:

**kind:**

```bash
make ui   # serves the UI on http://localhost:8090
```

**Your cluster:**

```bash
kubectl -n themis port-forward deploy/themis-core 8090:8080
```

Open <http://localhost:8090> and sign in with the initial admin password. `make quickstart` printed it. Themis made it at its first start; to read it again, on kind add `--context kind-themis-dev`:

```bash
kubectl -n themis get secret themis-initial-admin -o jsonpath='{.data.password}' | base64 -d
```

Themis starts once an admin account exists, and serves nothing else until then. It reads no alerts before. The initial admin password only creates that account. Create your admin account with a username and a password of your own. The username `admin` is taken: Themis keeps it for its own use. Creating it signs you in, and the initial admin password stops working. Opening Themis grants nothing by itself. To have Themis create the admin account at startup instead, see [the chart README](../deploy/helm/themis/README.md#create-the-admin-account-at-startup). Under Argo CD, see [Use with Argo CD or Flux](../deploy/helm/themis/README.md#use-with-argo-cd-or-flux).

The first page is then **Setup**. Its steps are sign-in, where you can add your identity provider (step 7), the model when the investigator is on and you didn't set it at install, with **Test the connection** to check it, and how alerts reach Themis: Themis reads them from Alertmanager, or Alertmanager sends them. What Helm already set is shown as done. **Status** then checks every part and says how to fix what doesn't work. A part that is off, such as the investigator or fixes, shows the Helm value that turns it on. Then break the rollout, in another terminal:

**kind:**

```bash
make demo-break
```

**Your cluster:**

```bash
kubectl -n shop set env deployment/checkout MODE=leak
```

| After | You see |
|---|---|
| about 2 minutes on kind | A checkout pod runs out of memory and crash-loops, Themis reads the alert from Alertmanager, and an incident appears |
| 1 to 5 minutes more, with the investigator and fixes, as on kind | The incident is **Investigating** while Themis and the model read the evidence, then **Waiting for your approval** of the rollback they suggest |
| seconds more, read-only | Themis collects the evidence and runs its checks. The incident is **Waiting for a suggested fix** |

Open the incident. It states the facts Themis's checks found, each citing its evidence by number, then every piece of evidence, numbered, each opening to a view of its kind with its raw data. **Collect more evidence**, under the list, has Themis read more of it, such as another pod's logs. On a read-only install, the title says what fails, such as "checkout runs out of memory.", and you suggest the fix below the facts, with a preview of what Themis would do with it as you type. Without fixes, Themis applies none: a fix it accepts is **Recommended**, and the page shows the exact change, the reason, and the kubectl command that makes it. With the investigator and fixes, the page opens with the fix it asks you to approve, and adds below the facts the exact change Themis would make, read from the live cluster, with every field the rollback changes and the pods it restarts, and the checks for and against it, in one line that opens.

## 5. Add the investigator

On kind, the investigator is on already: go on to step 6.

On your cluster, if the model needs a key, put it in a file of its own, and from there in a Secret, so it stays out of your shell's history. A newline at the end of the file is fine. Then upgrade with the investigator and its model:

```bash
kubectl -n themis create secret generic model-key --from-file=apiKey=$HOME/model-key
helm upgrade themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 -n themis --reuse-values \
  --set investigator.enabled=true \
  --set investigator.model.baseURL=https://api.openai.com/v1 \
  --set investigator.model.name=gpt-4.1 \
  --set investigator.model.apiKeySecret=model-key \
  --set investigator.model.schemaDialect=openai-strict \
  --wait
```

For Claude, set `investigator.model.provider=anthropic` and `investigator.model.name=claude-haiku-5-5`, and leave out the address and the schema dialect.

| Value | What it does |
|---|---|
| `investigator.model.provider` | `anthropic` for Claude through Anthropic's API, which needs no `investigator.model.baseURL`. Empty means an OpenAI-compatible endpoint. |
| `investigator.model.baseURL`, `investigator.model.name` | Your model. Leave them out to set the model on the **Setup** page instead, where its key is kept encrypted. |
| `investigator.model.apiKeySecret` | The Secret with an `apiKey` key, if the model needs one |

Leave out `investigator.model.apiKeySecret` if the model needs no key. `investigator.model.schemaDialect=openai-strict` is for OpenAI, which accepts Themis's reply schema in strict mode only in that form; leave it out for Ollama and vLLM. OpenAI's newer models also need `--set investigator.model.outputLimitField=max_completion_tokens --set investigator.model.temperature=default`.

Roll checkout back, then break it again:

```bash
kubectl -n shop rollout undo deployment/checkout
kubectl -n shop set env deployment/checkout MODE=leak
```

Within 1 to 5 minutes, the investigator reads the evidence and suggests a rollback, and Themis checks it. With fixes off, the incident is **Recommended**, with the reason "The executor is off. Apply the change yourself." and the command that makes the change: `kubectl rollout undo` to the revision before the break. Run it, and Themis closes the incident once checkout recovers, as "Recovered after a change outside Themis".

## 6. Turn on fixes and approve the rollback

On kind, fixes are on already.

On your cluster, upgrade with the executor, the only part that can change workloads, then roll checkout back and break it again, as in step 5:

```bash
helm upgrade themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 -n themis --reuse-values \
  --set executor.enabled=true --set executor.namespaces='{shop}' --wait
```

Click **Approve the rollback**. The investigator may suggest rolling back only the setting the rollout changed, MODE: since that is every change the rollout made, the page calls it a rollback too. You approve exactly what you were shown: if the workload changes first, the approval no longer applies. **Deny the rollback** waits for another fix; **Deny and close** closes the incident with no change.

| After | You see |
|---|---|
| seconds | **Applying**: the executor checks the Deployment still matches, tries the rollback without saving it, then applies it |
| 2 to 5 minutes | **Verifying**, then **Fixed**: every pod ready, no new out-of-memory kills, and stable for the whole check |

The timeline holds the whole record, from the alert to the result. To try again, roll checkout back (`make demo-fix`, or `kubectl -n shop rollout undo deployment/checkout`) and break it again. [The demo](demo.md#things-to-try) has more to try, such as denying a fix or fixing it yourself first.

## 7. Optional: sign people in through your identity provider

Themis accounts, on the **Accounts** page, are enough for a small team. With an OIDC provider, people sign in as themselves, each with a role, and an approval records who gave it. Any OIDC provider works, such as Dex, Google, Okta, Keycloak or Entra ID.

1. Register Themis with your provider as a web app. Set its redirect URL to Themis's `/auth/callback` as your browser reaches it. Through the port-forward above, that is `http://localhost:8090/auth/callback`; behind an ingress, something like `https://themis.example.com/auth/callback`.
2. Put the client secret in a Secret:

   ```bash
   kubectl -n themis create secret generic themis-oidc --from-literal=clientSecret=...
   ```

3. Write `oidc.yaml` with your provider's issuer, the client ID, and who gets which role:

   ```yaml
   oidc:
     issuerURL: https://idp.example.com
     clientID: themis
     redirectURL: http://localhost:8090/auth/callback
     clientSecret: {existingSecret: themis-oidc}
   access:
     - {role: admin, users: [you@example.com]}
     - {role: approver, groups: [sre]}
     - {role: viewer, groups: [engineering]}
   ```

4. Upgrade, and restart the port-forward once the core is back:

   ```bash
   helm upgrade themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 -n themis --reuse-values -f oidc.yaml --wait
   ```

   On kind, add `--kube-context kind-themis-dev`.

| Role | Can |
|---|---|
| `viewer` | See incidents, suggested fixes and their outcomes |
| `responder` | Also read evidence such as container logs |
| `approver` | Also suggest, approve and deny fixes |
| `admin` | Everything |

The admin account stays: Themis always needs one of its own, and the last can't be deleted. Someone who signs in but has no role sees nothing, and is told to ask a Themis admin. The break-glass token, in the `themis-tokens` Secret, still works for scripts and as a way in if the provider is down. The username is the `email` claim by default; set `oidc.usernameClaim` and `oidc.groupsClaim` if your provider uses others. For Dex or Okta, add `groups` to `oidc.scopes` to receive groups. More in [People and roles](configuration.md#people-and-roles).

## From a checkout, for contributors

To run Themis built from your checkout on kind, in place of the published release, add `CHART=local` to `make quickstart` in step 1. It builds the images, loads them into kind, and installs the chart from `deploy/helm/themis`:

```bash
make quickstart CHART=local MODEL_PROVIDER=anthropic MODEL_KEY_FILE=~/anthropic-key
```

`make themis-up`, on a cluster from `make kind-up` and `make monitoring-up`, does the same for any OpenAI-compatible endpoint, such as Ollama: `make themis-up MODEL_URL=... MODEL_NAME=... MODEL_KEY_SECRET=model-key`. In later steps, upgrade with `deploy/helm/themis` in place of the published chart and its version.

## Clean up

**kind:**

```bash
make kind-down
```

**Your cluster:**

```bash
helm uninstall themis -n themis
kubectl delete -f https://raw.githubusercontent.com/hzerrad/themis/v0.1.0-alpha3/scripts/dev/demo/checkout.yaml   # also deletes namespace shop
```

The bundled PostgreSQL's volume survives an uninstall: delete it, or the `themis` namespace, to remove the data too.
