# Configuration

Themis reads one YAML file, `themis.yaml`, for how it is installed, and with the Helm chart takes its profiles and global settings from [custom resources](#configuration-resources) that apply without a restart. The chart renders the file from its values; for a local run, see [`scripts/dev/themis.yaml`](../scripts/dev/themis.yaml). A commented example is in [`deploy/config/themis.example.yaml`](../deploy/config/themis.example.yaml), and [`deploy/config/themis.schema.json`](../deploy/config/themis.schema.json) is its JSON Schema: editors with YAML language support complete and validate the file as you type.

Unknown keys are errors, and Themis reports every problem at once and refuses to start rather than run half-configured.

## Read-only, investigator, fixes

A default install is read-only: Themis collects evidence and runs its checks, sends no evidence to a model and changes no workload, and each incident waits for a fix suggested by a person or a tool. Two chart values turn on the rest, each on its own:

| Step | Helm values | Evidence sent outside the cluster | Changes to workloads |
|---|---|---|---|
| Read-only (default) | None | None | None |
| Investigator | `investigator.enabled=true`, and the model in `investigator.model` | To the model. A model in the cluster keeps it there | None |
| Fixes | `executor.enabled=true`, and the namespaces it may change in `executor.namespaces` | None, unless the investigator is on | Each fix after a person approves it, only in those namespaces. Putting back one that made things worse needs no approval by default |

With the investigator off, the chart sets `investigators.disabled`. With the executor off, it sets no `executor`.

Without fixes, a fix Themis accepts is a [recommendation](#recommendations): the incident page shows the exact change, why Themis doesn't apply it, and the kubectl commands that make it. A person runs them, and Themis judges the change as any change made outside it. The same holds with fixes on, for a workload outside `executor.namespaces`, a fix outside `executor.fixes`, or a workload Argo CD or Flux manages.

## Top level

| Key | Required | Meaning |
|---|---|---|
| `enrolledNamespaces` | yes | Namespaces Themis may act on. Alerts about any other namespace are recorded as rejected. Each also needs RBAC, which the chart renders per namespace. |
| `alerting.mode` | no | How alerts reach Themis: `poll`, Themis reads Alertmanager, or `push`, Alertmanager sends them to the webhook. Empty starts in poll mode, and the Setup page can switch it. See [Connecting your Alertmanager](#connecting-your-alertmanager). |
| `alerting.alertmanager` | no | The Alertmanager whose active alerts Themis reads in poll mode. The Setup page sets the address when none is given. |
| `intake.bearerTokenFile` | yes | File holding the token Alertmanager must send when it sends alerts to Themis's webhook. Read on every request, so rotating the Secret needs no restart. |
| `intake.url` | no | Where Alertmanager reaches the webhook, for the steps the Setup page shows. The chart sets it. |
| `intake.tokenSecret` | no | The Secret, in Themis's namespace, whose `intake` key holds the token, for the same steps. The chart sets it. |
| `intake.alertmanagerSecret` | no | A Secret the install manages, with a `token` key holding the token, in Alertmanager's namespace and each enrolled one. The Setup page's steps use it instead of copying the token. The chart sets it from `alerting.webhook.tokenSecret`. |
| `intake.alertmanagerConfigs` | no | The chart made an AlertmanagerConfig in each enrolled namespace, so the Setup page says the operator's step is done. The chart sets it. |
| `investigators.bearerTokenFile` | yes | Token the investigator must send to the core's gRPC API. |
| `settings.keyFile` | no | File holding the secret that encrypts secret settings made on the Setup page, such as the model's key. Themis makes it at its first start, in the `themis-tokens` Secret, and never changes it. Losing or changing it makes those settings unreadable: set them again. |
| `model.provider`, `model.baseURL`, `model.name`, `model.apiKey`, `model.strictOutput`, `model.schemaDialect` | no | What the install set for the investigator's model; the chart sets them from its `investigator.model` values. The Setup page can't change these, and sets only what's left; see [The model on the Setup page](#the-model-on-the-setup-page). `model.provider` is the API the investigator speaks: `openai` (the default) for any OpenAI-compatible API, or `anthropic` for Claude models through Anthropic's own API. Anthropic's needs no address, so the Setup page shows only its model name and key. An address set at install fixes the provider, `model.strictOutput` and `model.schemaDialect` with it. How an OpenAI-compatible API is asked for its reply is the chart's too: `investigator.model.outputLimitField`, `max_tokens` (the default) or `max_completion_tokens`; `investigator.model.temperature`, a number (`0` by default) or `default` to send none; and `investigator.model.schemaDialect`, `as-is` (the default) or `openai-strict`, which sends the reply schema in the form OpenAI's strict mode accepts: every object closed, every field required, an optional one allowed to be null, and a map such as a fix's containers as a list of entries. Themis turns each reply back and checks it against its own schema. For OpenAI's newer models, set all three: `max_completion_tokens`, `default` and `openai-strict`. Ollama and vLLM take the defaults. |
| `investigators.disabled` | no | No investigator is installed. Themis collects evidence and runs its checks, then each incident waits (`awaiting_suggestion`) for a fix suggested by a person or a tool outside Themis. If none comes within `externalProposals.window`, it closes, unless its checks still find the failure: see [never closed while it still fails](#never-closed-while-it-still-fails). The chart sets it unless `investigator.enabled` is `true`, and the investigator is off by default. |
| `api.bearerTokenFile` | yes | Admin token for the HTTP API and the UI. It keeps working when people sign in through OIDC. |
| `api.initialAdmin.passwordFile` | no | File holding the initial admin password, which signs in only to create the first admin account (see [People and roles](#people-and-roles)). Themis makes it at its first start. It can't be set with `api.adminAccount`. |
| `api.initialAdmin.secret` | no | The Secret, in Themis's namespace, whose `password` key holds it, for the command the sign-in page shows. The chart sets it. |
| `api.adminAccount.username` | with `api.adminAccount` | An admin account Themis creates at startup while no admin account exists, and never changes after. |
| `api.adminAccount.passwordHashFile`, `.passwordFile` | one of them | Files holding that account's password hash, argon2id or bcrypt, or the password itself. The hash wins when both exist. Read only while the account must be created. A missing or unusable one then stops Themis from starting. |
| `api.oidc` | no | Let people sign in through an OIDC provider; see [People and roles](#people-and-roles). |
| `api.access` | no | Roles for people who sign in, by username or group. |
| `approvals.requireAnotherApprover` | no | `true` refuses the approval of a fix by the person who suggested it: someone else must approve it. Off by default: a person may approve their own suggestion, and the timeline says "Suggested and approved by <username>." See [People and roles](#people-and-roles). |
| `executor.address`, `executor.bearerTokenFile` | no | Where `themis-executor` listens, and the token it requires. Without `executor`, every fix is a [recommendation](#recommendations), never put to a person to approve. |
| `executor.namespaces` | with `executor` | The namespaces the executor may change, each also in `enrolledNamespaces`. The chart renders the executor's Roles only there, and passes the list to the executor, which refuses an action in any other namespace. A fix in another namespace is a recommendation. |
| `executor.fixes` | no | The fixes the executor may apply, by name, such as `deployment.rollback-to-revision`. Empty: every fix Themis has. The executor gets the list too, and refuses any other fix before writing, even one approved. Any other fix is a recommendation. A name Themis has no fix for stops Themis and the executor from starting. |
| `notifications.webhook.url` or `.urlFile` | no | Where escalations are POSTed. Use `urlFile` when the URL embeds a key. |
| `notifications.webhook.bearerTokenFile` | no | A token sent with each notice. |
| `notifications.externalURL` | no | Where people reach the UI, used for links in notices. |
| `externalProposals` | no | Who outside Themis may suggest fixes; see [below](#fixes-suggested-from-outside). |
| `resources.namespace` | no | Read profiles and global settings from custom resources, with this as Themis's own namespace. The chart sets it. |
| `metrics` | no | Where Themis reads how much memory and CPU containers use; see [Metrics](#metrics). The Kubernetes metrics API is on by default. |
| `scenarios.disabled` | no | [Scenario packs](scenarios.md) to turn off, by name. Every pack is on otherwise, each bringing its profile and checks. A name no pack has stops Themis from starting. |
| `profiles` | no | Incident classes of your own, below, on top of the scenario packs'. Set either this or `resources`, not both. |

## The model on the Setup page

The Setup page's model step, shown when the investigator is on, sets what the chart left unset for the investigator's model, and tests its connection. What Helm set is listed once, under "Set in Helm.", and isn't offered. The rest is asked for by provider:

| Provider | Asked for |
|---|---|
| OpenAI-compatible (`openai`) | Address, model, API key (optional), reply format |
| Anthropic (`anthropic`) | Model, API key |

The reply format is the chart's `investigator.model.strictOutput` and `investigator.model.schemaDialect` together: **Strict** (`true`, `as-is`), as Ollama and vLLM take it; **OpenAI's strict form** (`true`, `openai-strict`), which OpenAI needs; and **Not strict** (`false`). The key is encrypted with `settings.keyFile` and never shown again. A saved change applies from the next investigation. The step is done once the model has a name, and an address unless its provider is Anthropic. The save button shows only when something is left to set.

**Test the connection** sends the model one small request with the values in the form, saved or not. Nothing is saved. The investigator makes the request, since only it may reach the model, and makes it as in an investigation: the same provider, address, key, reply format, output limit field and temperature. The reply schema has two fields, and the output limit is 512 tokens unless `investigator.model.maxOutputTokens` sets one. A key typed and not saved goes to the investigator for that request only. Without one, the test uses the key stored on the page or set in Helm. The model has 20 s to answer. One test runs at a time, and only admins can run one. The core logs one line per test with its outcome, provider, HTTP status and latency, never the key or what the model was sent.

| Result | Means |
|---|---|
| Connected. claude-haiku-5-5 answered in 1.2 s in the reply format. | Investigations can use the model. |
| Failed. Anthropic refused the key (401). | The key is wrong or revoked. |
| Failed. No model named gpt-4.2 at https://api.openai.com/v1 (404). | The endpoint serves no model by that name. |
| Failed. No chat completions at http://ollama:11434 (404). Check the address, such as https://api.openai.com/v1. | The address lacks its API path, usually `/v1`. |
| Failed. No answer from http://ollama:11434/v1 within 20 s. | The model is too slow or overloaded. |
| Failed. Can't connect to http://ollama:11434/v1 (connection refused). Check the address, and that investigator.egressCIDR and investigator.egressPorts allow it. | Nothing listens at the address, or the NetworkPolicy blocks its address or port: see the chart's `investigator.egressCIDR` and `investigator.egressPorts`. |
| Failed. https://api.openai.com/v1 refused the request (400): *the provider's text*. *Remedy.* | The provider refused a setting. The remedy names it when the text does, such as `investigator.model.outputLimitField=max_completion_tokens`. |
| Failed. The model answered, but not in the reply format. *Remedy.* | The one remedy that applies: OpenAI's strict form, Not strict, its Helm value, or a larger model. |
| Failed. The reply was cut off at 512 tokens. Raise investigator.model.maxOutputTokens for a model that reasons. | The model reasons past the output limit. |
| No investigator is connected. Themis can't reach the model without it. | The investigator isn't running, or isn't connected to the core. Status says which. |
| Not tested. Enter the address and the model first. | The form lacks what the provider needs. |

## People and roles

**No admin account, no Themis.** Until an account has the `admin` role, Themis serves one thing: creating the first admin account. Everything else answers with "No admin account. Create the first admin account to start Themis." That covers the API (409), the investigator's and agents' gRPC API (`FAILED_PRECONDITION`), and alert intake (503, so Alertmanager sends the alerts again later). The probes and metrics stay up. An admin through the identity provider doesn't count, and the same holds again if the admin accounts are ever gone, as from a database restored without them. The first admin account is created in one of two ways.

**With the initial admin password**, the default. Themis makes it at its first start, in the `themis-initial-admin` Secret:

```bash
kubectl -n themis get secret themis-initial-admin -o jsonpath='{.data.password}' | base64 -d
```

The sign-in page offers it while no admin account exists. It signs in as `initial-admin` for an hour at a time, and can only create the first admin account. Whoever creates that account chooses its password, and creating it signs them in with it. That retires the initial admin password for good and ends the sessions it started. The break-glass token can create the first admin account too, from the page or a script. Either way, creating it retires the initial admin password. Ten wrong tries in a row lock the initial admin password for 15 minutes. Themis reads it from `api.initialAdmin.passwordFile` at each try, compares it in constant time, and never stores, logs or shows it. The core logs `signed in with the initial admin password` at each use, and `initial admin password retired` with the admin who retired it. Reaching Themis grants nothing by itself, through `kubectl port-forward` or otherwise. Anyone who can read Secrets in Themis's namespace can read the password, as they can the break-glass token.

**With an admin account the install configures**. Set `api.adminAccount`, or the chart's `initialAdmin.account` values, with a Secret holding the password's hash or the password itself. At startup, while no admin account exists, Themis creates that account with the password the install chose. That password isn't temporary. The record names the Helm chart as the account's maker. Themis never changes the account after. Change its password in Themis, as for any account. A username taken by an account without the `admin` role is left as it is, and logged. No initial admin password exists then. See the [chart README](../deploy/helm/themis/README.md#create-the-admin-account-at-startup).

**Themis accounts** are for teams without an identity provider. An admin makes them on the **Accounts** page. Each has a username, which can't be `admin`, kept for Themis's own use, a password of at least 12 characters, and a role, which applies at once when changed. Passwords are kept only as hashes: argon2id, or bcrypt for an account the install configured with a bcrypt hash. Ten wrong passwords in a row lock an account for 15 minutes, and a failed sign-in never says whether the username exists. A new password ends the account's sessions everywhere. A password an admin sets, making an account or resetting one, is temporary, except the first admin account's. At the next sign-in, its holder must choose their own before anything else, so no admin knows a password in use. Admins can't change their own role or delete themselves, so no one locks themselves out by accident. No one can delete the last admin account or take its role ("Refused. root is the last admin account."), even when the identity provider signs admins in. Sign-in with a password needs HTTPS everywhere but `localhost`: its cookie is secure, so plain HTTP over a network can't sign in.

**The record** of accounts says who did what, to which account, and when: an account created, by a person or by the Helm chart, deleted, given a role or a temporary password, a password chosen, and each sign-in with the initial admin password and its retirement. Entries are only ever added, in the same transaction as the change. Admins read it on the **Accounts** page, and at `GET /v1/audit/accounts`, as JSON, newest first, its last 200 entries. The core logs each change too.

Every approval made with the break-glass (admin) token is recorded as `admin`. With `api.oidc`, people also sign in through your identity provider, and each approval and suggestion records who made it. Any OIDC provider works, such as Dex, Google, Okta, Keycloak or Entra ID.

```yaml
api:
  bearerTokenFile: /var/run/secrets/themis/admin
  oidc:
    issuerURL: https://idp.example.com
    clientID: themis
    clientSecretFile: /var/run/secrets/themis-oidc/client-secret
    redirectURL: https://themis.example.com/auth/callback
  access:
    - {role: admin, users: [alice@example.com]}
    - {role: approver, groups: [sre]}
    - {role: viewer, groups: [engineering]}
```

With the chart, set the `oidc` and `access` values instead; see the [chart README](../deploy/helm/themis/README.md#sign-people-in).

### `api.oidc`

| Key | Required | Meaning |
|---|---|---|
| `issuerURL` | yes | The provider's issuer, for example `https://accounts.google.com` |
| `clientID` | yes | The client ID the provider gave Themis |
| `clientSecretFile` | yes | File holding the client secret. Read at each sign-in, so rotating the Secret needs no restart. |
| `redirectURL` | yes | Themis's `/auth/callback` as the browser reaches it, below |
| `usernameClaim` | no | The ID token claim used as the username. Default `email`. |
| `groupsClaim` | no | The ID token claim listing the person's groups. Default `groups`. |
| `sessionTTL` | no | How long a sign-in lasts. Default `8h`. |
| `scopes` | no | Scopes to ask for. `openid` is always added. Default `email` and `profile`. |

**The redirect URL** is where the provider sends the browser back after sign-in. It must be Themis's `/auth/callback` at the address people type in their browser, not the in-cluster Service: behind an ingress at `https://themis.example.com`, it is `https://themis.example.com/auth/callback`; through `kubectl port-forward` on port 8090, it is `http://localhost:8090/auth/callback`. Register the same URL with the provider. Over HTTPS, the session cookie is sent only over HTTPS.

**Sign-in** asks the provider for `openid` plus `scopes`. Providers differ on groups: Dex and Okta send them only when asked for the `groups` scope, so add it there; Google and Entra ID refuse that scope, so leave it out and grant roles by username, or use groups the provider sends by default. When the username is the email, Themis refuses an address the provider says isn't verified. Themis reaches the provider when the first person signs in, so it starts even while the provider is down.

### `api.access`

Each entry gives a role to `users` (usernames), `groups`, or both. When someone matches several entries, the most trusted role wins.

| Role | Can |
|---|---|
| `viewer` | See incidents, the fixes Themis suggests, and their outcomes. Evidence is listed, but its content, such as logs, is hidden. |
| `responder` | Everything a viewer can, and also read the evidence itself, such as container logs |
| `approver` | Everything a responder can, and also suggest, approve and deny fixes |
| `admin` | Everything. Today this is the same as approver. |

**With no role,** someone who signs in but matches no entry sees nothing. Themis tells them who they're signed in as, and to ask a Themis admin to add them.

**The admin token** still works with OIDC on, and acts as an admin. Keep it as a way in when the provider is down. What it does is still recorded as `admin`, since anyone holding it looks the same.

**What is recorded:** an approval or denial records the person's username, and a denial their reason, as they wrote it: "Denied by alice. Reason: not during the sale." A suggestion records its source as `person:<username>`, `person:initial-admin` for the initial admin password, or `admin-token` for the admin token, and policy rules see it as `proposal.source`. Records from versions before the initial admin password may name `person:setup`: someone who came in through port-forward before setup finished. Each person has their own limit on suggestions.

**Approving your own suggestion** is allowed by default, and recorded as such: "Suggested and approved by alice." To require a second person, set `approvals.requireAnotherApprover: true`, or the chart's `approvals.requireAnotherApprover` value. The UI then shows "Another approver must approve this fix." in place of the button, and the API refuses with 403: "Refused. A fix needs an approver other than the person who suggested it." It applies to fixes a person suggested while signed in (`person:<username>`). Fixes from the investigator, an agent or the admin token are unaffected.

**Denying a fix** keeps the incident open by default: it waits (`awaiting_suggestion`) for another fix, and keeps waiting while its checks find the failure, as [never closed while it still fails](#never-closed-while-it-still-fails) says. An approver can suggest one, an agent can, or an approver can click **Investigate again**. **Deny and close**, `{"close": true}` with `POST /v1/actions/{id}/deny`, closes the incident with no change instead, and **Close**, `POST /v1/incidents/{id}/close` with an optional `{"reason": "…"}`, closes one that waits for a suggested fix: "Closed by alice. Reason: handled by the vendor."

## Configuration resources

With the chart, configuration lives in two custom resources, so it can be applied with `kubectl` or kept in Git. Changes apply without a restart.

### IncidentProfile

Its spec is a [profile](#profiles), without `name`: the resource's name is the profile's. Where it lives decides what it applies to:

| Namespace | Applies to | An incident records it as |
|---|---|---|
| Themis's own | Every enrolled namespace | `rollout-regression` |
| An enrolled namespace | Only that namespace. On equal priority, it beats a profile from Themis's namespace. | `shop/rollout-regression` |
| Any other | Nothing, and its status says so | |

Anyone who can write an `IncidentProfile` in a namespace chooses what Themis may read and propose there, so grant it with Kubernetes RBAC as you would other write access. A team can't reach another namespace, and it can't go past the `ThemisConfig` ceiling.

The chart's `profiles` value installs resources in Themis's namespace. An `IncidentProfile` there with the same name as a scenario pack's profile replaces it; if it is refused, the pack's applies.

### ThemisConfig

One per cluster, named `themis`, and optional. The chart's `themisConfig` value installs it.

```yaml
apiVersion: themis.dev/v1alpha1
kind: ThemisConfig
metadata:
  name: themis
spec:
  enrolledNamespaces: [shop]   # narrows the chart's list; it can't widen it
  autonomyCeiling: observe     # stops Themis making changes anywhere
  externalProposals: {}        # see "Fixes suggested from outside"
```

`enrolledNamespaces` can only narrow the chart's list, because that list is what grants Themis its permissions, and Themis never creates permissions while running. A namespace outside it is ignored and the status says so.

### Status

Each resource says whether it is in use:

```bash
kubectl get incidentprofiles -A
kubectl -n shop get incidentprofile rollout-regression -o jsonpath='{.status.conditions}'
```

A resource that fails validation, such as a policy rule that doesn't compile or an unknown evidence template, is refused with the reason in its status. Its previous version keeps applying until the core restarts. Two profiles with the same priority in the same place can't both apply: the older one stays.

What a change does to work already under way:

- A new investigation or decision uses the configuration in force at that moment, and records the digest of the policy it used.
- A fix already waiting for approval keeps the decision it got.
- If a profile is removed, an incident using it that hasn't reached a decision stops and says so.

`helm upgrade` updates the custom resource definitions before anything else. `helm uninstall` keeps them, and the resources you created.

## Fixes suggested from outside

An agent or a person can suggest a fix for an incident. A suggestion authorizes nothing: it passes the same checks as the investigator's own, then policy and approval. What fails a check is kept, with the reason.

```yaml
externalProposals:
  window: 15m
  sources:
    - serviceAccount: sre-agents/triage   # namespace/name
      namespaces: [shop]                  # incidents it may read and suggest fixes for
      capabilities: [deployment.rollback-to-revision]
      perMinute: 6
      ceiling: internal                   # sensitive also lets it read container logs
```

**People** with the `approver` role suggest a fix on the incident's page, while Themis investigates or the incident waits for a suggestion. The page offers every fix the incident's profiles offer, each with its values, such as a revision, a memory limit or a probe timeout, and cites all the evidence Themis collected.

**Agents** call the `ProposalService` gRPC API on port 9090: `ListIncidents`, `GetIncident`, and `SubmitProposal` with `incident_id` instead of `lease_id`. `GetIncident` lists the fixes the agent may suggest for that incident, each with what it does and the JSON Schema of its parameters. A suggestion names the fix in `capability_name` and gives `params` as that schema describes, for example `"capability_name": "deployment.rollback-to-revision", "params": {"revision": 1}`; parameters that don't fit are rejected with the reason. The older `rollback_to_revision` field still works. Each sends a Kubernetes ServiceAccount token issued for the audience `themis`, for example from a [projected volume](https://kubernetes.io/docs/concepts/storage/projected-volumes/#serviceaccounttoken), and Themis checks it with the API server. A token for another audience is refused. Add the agent's namespace to the chart's `networkPolicy.agentNamespaces`.

**HolmesGPT** suggests fixes through an adapter the chart installs. Point it at an existing HolmesGPT (0.25 or later) with its API key:

```bash
kubectl -n themis create secret generic holmes-key --from-literal=apiKey=...   # HolmesGPT's HOLMES_API_KEY
helm upgrade themis oci://ghcr.io/hzerrad/charts/themis --version 0.1.0-alpha3 -n themis --reuse-values \
  --set holmesgpt.enabled=true --set holmesgpt.url=http://holmes-holmes.holmes --set holmesgpt.apiKeySecret=holmes-key
```

The chart adds the adapter as a source with its own service account, in the enrolled namespaces, and lets it reach the core. It may suggest any fix the incident's profiles offer. To narrow that, list fixes in `holmesgpt.fixes`, such as `--set holmesgpt.fixes='{deployment.rollback-to-revision}'`. Themis then refuses any other fix from it. Each incident waiting for a suggestion, or that Themis couldn't decide, is put to HolmesGPT once, with the checks and evidence Themis collected, but never container logs: HolmesGPT reads the cluster itself. An incident that offers no fix isn't put to it. The adapter asks in two turns. First HolmesGPT investigates with its own tools. Then the adapter gives it the fixes the incident offers, each with what it does and the JSON Schema of its parameters, and HolmesGPT chooses one or none. Its answer must be JSON naming the incident's own workload and a fix on offer, with parameters that fit that fix's schema. Anything else, including a free-text answer, suggests nothing, and the adapter's log says why. What it does suggest is checked like any other suggestion, shows as from `holmesgpt` with the identity Themis verified, and needs approval like any fix. What HolmesGPT ran and found is kept as notes on the suggestion, for people, never its tools' output. **HolmesGPT is only as good as its model:** tried with a small local model (qwen3:8b), it ran no tools when given Themis's evidence, and when asked without it, every tool call it wrote failed. Use a model you'd trust with HolmesGPT on its own.

**People** send the same request as JSON to `POST /v1/incidents/{id}/proposals`, signed in with the [approver role](#people-and-roles) or with the admin token. A signed-in person is recorded as `person:<username>`. The admin token is recorded as `admin-token`, since anyone holding it looks the same.

**A preview** of a suggestion, `POST /v1/incidents/{id}/proposals/preview` with the same request, says what Themis would do with it, for approvers: judged and decided by the same code as a suggestion, against the cluster and the policy, and kept nowhere. Nothing goes on the timeline, nothing is queued or sent, and the suggester's limit is untouched. It answers `accepted`, a `verdict` such as "Themis would accept this raise.", the `reason` for a refusal, the checks `for` and `against` it with their reasons, and, for a fix Themis would accept, `then`, what policy does with it, such as "Then policy rule raise-needs-approval of the oom-limit-too-low profile requires a person's approval." For a fix Themis can't apply, the verdict is "Themis would recommend this raise." and `then` says why, such as "The executor is off. Apply the change yourself." The incident page shows it beside the suggest form as you edit.

**When a suggestion is taken:** while Themis investigates, for `window` after it couldn't decide, and, without an investigator, for `window` from when the incident opens. `window` defaults to 15 minutes with sources or without an investigator, and to none otherwise. During it the incident stays `inconclusive` rather than closing. A suggestion made while the investigation runs is used if the investigator has no accepted fix of its own, including when the investigator fails.

**A refused suggestion** doesn't close the incident. When the checks, the fix itself or policy refuse a fix a person or an agent suggested, the refusal and its reason go on the timeline, and the incident waits (`awaiting_suggestion`) for another. The same holds for any refused fix, the investigator's included, once a person has denied a fix for the incident or had it investigated again, and for the investigator's refused fix while the checks find the failure: Themis then [refers it to a person](#never-closed-while-it-still-fails). A fix Themis can't apply is a [recommendation](#recommendations): the incident waits for a person to make the change.

**What policy sees:** rules can read `proposal.source`, `proposal.authenticated` and `proposal.external`, all strings. To send every outside suggestion to a person, or refuse them, write a rule on `proposal.external == "true"`.

**Limits:**

- Themis governs what is suggested through it, not what an agent does with its own credentials.
- An incident outside a source's `namespaces` looks the same as one that doesn't exist: the source gets "not found", nothing is stored on the incident, and the core logs the attempt.
- `SubmitProposal` must cite evidence Themis collected and name the incident's exact target, UID included. Naming another target is recorded as a safety event.
- Evidence an agent reads is already redacted. Anything above its `ceiling` is withheld, and the response says how many items.
- In-cluster gRPC isn't encrypted yet, so these tokens rely on the NetworkPolicy, like the investigator's. Tokens issued for `themis` can't be replayed against other services.
- Themis remembers a token it accepted for a minute, or until it expires if sooner, and one it refused for 5 seconds. A ServiceAccount deleted meanwhile keeps access for up to that minute.
- Each address may try 30 tokens a minute that Themis hasn't recently accepted, and each source may make 120 `ListIncidents` and `GetIncident` calls a minute. Past either, the call gets `RESOURCE_EXHAUSTED`.

## Profiles

A profile says which alerts belong to an incident class, what an investigation may look at, what it may propose, and how proposals are decided.

Each [scenario pack](scenarios.md) brings one, named after the pack: `rollout-regression` is in [`scenarios/rollout-regression/scenario.yaml`](../scenarios/rollout-regression/scenario.yaml). A profile of your own, in the file or as an `IncidentProfile`, with the same name replaces the pack's entirely, so you can tighten its policy without changing Themis: copy the pack's profile and edit it. On equal priority, your own profile wins over a pack's.

```yaml
profiles:
  - name: rollout-regression
    priority: 100
    match:
      alertNames: [KubePodCrashLooping, KubePodOOMKilled]
      labels: {severity: warning}        # optional; all must match
      targetKinds: [Deployment.apps]
    evidence:
      initial: [rollout_history, pod_states, target_events, referenced_config, revision_health]
      allowed: [rollout_history, pod_states, target_events, referenced_config, container_logs_tail, revision_health]
    checks: [failure_onset_after_rollout, failures_came_with_rollout, oom_killed_new_revision]   # optional; none means all
    capabilities: [deployment.rollback-to-revision]
    justifiedBy:                         # for each fix, the checks that justify it
      deployment.rollback-to-revision: [failure_onset_after_rollout]
    symptoms: [failure_onset_after_rollout, oom_killed_new_revision]   # optional; none means the justifying checks
    guidance: |                          # optional
      A rollback is right when the latest rollout brought the failures: the
      revision before it ran without failing where the current one fails. ...
    investigation: {maxSteps: 8, maxEvidenceRequests: 6, timeout: 5m}
    policy: {...}
    verification: {window: 5m, stability: 2m}
```

### Matching alerts

An alert is resolved to the workload it is about: the object its labels name (`deployment`, `statefulset`, `daemonset`, `job_name`, `persistentvolumeclaim`, `pod`), followed up controller owner references to the top. A `themis_target=<Kind.group>/<name>` label overrides that. Every profile whose `alertNames`, `labels` and `targetKinds` all match applies to the incident. Priority only orders them: the highest-priority one is the incident's primary profile, the one it is shown and grouped under. Priorities must be unique among your profiles, and among the packs'. Alerts that match no profile are recorded as rejected, with the reason.

Alerts with the same primary profile and target join one open incident.

### Combined profiles

When several profiles match, such as two scenario packs that both answer `KubePodOOMKilled`, the incident gets all of them combined:

| What | Combined |
|---|---|
| Checks | Every check any of them runs, each once |
| Evidence | Every `initial` template any of them collects first, and every `allowed` one any of them allows |
| Fixes | Every fix any of them offers |
| Root causes | Each pack's, the primary's first, each name once |
| Guidance | Each profile's, introduced by its name and the fixes it offers, so the investigator knows which part is about which fix |
| Investigation | The largest `maxSteps`, `maxEvidenceRequests` and `timeout` among them |

The investigator decides which fix the evidence supports. Each fix is then decided only by the profiles that offer it: a profile's policy governs its own fixes, never another profile's, and each one's [justifying checks](#justifying-checks) must hold. When several profiles offer the same fix, each one's policy decides it, mode and all, and the strictest outcome wins: `deny` over `require_approval` over `allow`. The shortest `approvalTimeout` and the longest `verification` among them apply. A fix none of the incident's profiles offers is refused, whoever suggests it.

So a rule that protects a workload belongs in every profile that offers a fix. Themis's own protections, such as [never changing a workload GitOps owns](#gitops), apply to every fix before any profile's policy. An incident that matched one profile is decided exactly as before.

### Evidence templates

The investigator cannot query the cluster: it can only ask for a template by name. `initial` templates are collected before it starts; `allowed` ones it may request.

| Template | What it reads |
|---|---|
| `rollout_history` | The Deployment's rollout progress and conditions, when its template last changed and by which field manager, GitOps ownership markers, each ReplicaSet revision with its images, resource limits and probe timings (never what a probe calls), and what the current revision changed from the one before it: in what its pods run, such as an image, an environment variable, a command, a limit, a probe or a volume, or only in their labels and annotations, as `kubectl rollout restart` does. A value that may hold a secret, such as an environment variable's or a command, is named, never shown |
| `pod_states` | Each pod: its revision, readiness, and each container's current state and last termination, where `OOMKilled` shows. A pod shutting down is counted, not listed, and belongs to no revision. When a Deployment goes back to an earlier pod template, Kubernetes takes up that template's ReplicaSet again, and the pods it is still stopping would otherwise pass for the new revision's |
| `target_events` | Recent events of the Deployment, its ReplicaSets and its pods, except pods shutting down |
| `referenced_config` | The ConfigMaps and Secrets the pod template refers to, and when each ConfigMap last changed. Names and times only. Secrets are listed by name and never read. |
| `container_logs_tail` | The end of one container's logs, the pod needing attention most by default. Classified `sensitive`. |
| `container_memory` | For each container of the current revision's pods, those injected outside the pod template, such as a mesh's sidecar, too: its memory request and limit, the memory it uses now and at its peak over a window (`window`, 1h by default), each the highest among the revision's pods and as a share of the limit, and which [metrics source](#metrics) said so |
| `container_cpu` | For each container of the current revision's pods, injected ones too: its CPU request and limit, the cores it uses now, and the share of its CPU periods throttled over a window (`window`, 1h by default), and which [metrics source](#metrics) said so |
| `revision_health` | How the pods of the current revision, and of the one before it, ran, from a [metrics source](#metrics) with history: when it first and last has them, their restarts and OOM kills, and their CPU throttling, each with when it first showed; and how much of its memory and CPU limits each container used on average over the same time since each revision started, and the one before over its last that long too. The current revision is read from its rollout, the one before from its ReplicaSet's creation. When the history has nothing of the one before, how much of its limits the current one used before it was first throttled, and since. Without a source with history, it is missing, with why |
| `neighbour_health` | How the other Deployments and StatefulSets in the target's namespace run, failing ones first, at most 50: how many pods each asks for, has and has ready, and what its pods' status shows wrong, a pod not ready or a container that died, with when that began, as far as the status dates it, and when it recovered. A container that died once began failing when it died; one that died again since, somewhere between its pod's start and its last ended run. For a Deployment with no pod left, when a [metrics source](#metrics) with history last saw the pods of its newest ReplicaSet, read from a minute before the target's rollout, or that it saw none since. State only, never pod specs |
| `named_services` | The Services in the target's namespace its own failures name by address, in the error lines of its failing pods' logs, of each container's run that last ended or its current run, and in the warning events about its pods: a Service's name with a port or after a scheme, its name with its namespace or `.svc` after it, or its cluster IP. A bare word, such as `cache`, isn't an address. For each, at most 20: the address and where it was read, whether its port is one the Service serves, which other Deployments and StatefulSets its selector selects, and whether it selects the target's own pods; how many ready endpoints its EndpointSlices list, since when it has had some, from the slices and the pods behind them, or since when none, from when the slices last changed, or, with no pod of the neighbours left, a minute after a [metrics source](#metrics) with history last saw them. Never env values or ConfigMap data. Needs `list` on Services and EndpointSlices, which the chart grants |

**Themis's own fix** is evidence too. When an incident opens on a workload that runs a fix Themis applied for an earlier incident, its exact template and nothing changed since, the new incident follows that one: its page says "Follows Themis's fix on an earlier incident, 4m before this incident opened: raised search's CPU limit from 200m to 300m.", with a link, and its evidence begins with `themis_fix`, from Themis's own record rather than the cluster: the earlier incident, what the fix did and when, how its verification ended, the revision it replaced, and the symptoms that incident's checks found in it. The investigator reads it with the rest, and the checks too: the rollout was Themis's own fix, not a new version that may have brought the failure, and the revision it replaced failed, even once its pods are gone. So a raise that wasn't enough can be followed by another, which a person approves. A restore isn't followed: it puts back what a person left.

No template returns pod specs, where environment variables often hold literal secrets. Every item is redacted before it is stored or sent: bearer and basic credentials, JWTs, private keys, cloud and API keys, `password=`-style pairs, and credentials in URLs.

### Predicates

Deterministic facts, decided from the evidence by checks ([how a check is written](checks.md)): Themis's own, which every profile may run, and those the scenario packs bring. Each is `true`, `false` or `unknown`, and cites the evidence it used. `unknown` means the evidence cannot decide; policy should treat it as *not true*.

A profile runs every check unless its `checks` lists the ones to run, in the order it lists them. Whenever an incident's profiles offer a fix, Themis also runs `gitops_managed`, and reads `rollout_history` for it, whether or not a profile names them: [whether Themis may change the workload at all](#gitops) depends on it. A name Themis doesn't have stops Themis from starting, or for a custom resource, keeps the profile from applying. Policy rules see only the checks the profile runs, so a profile whose rules read a check it doesn't run, or a check that doesn't exist, is refused the same way, with a message naming the rule. Without that, the rule couldn't be evaluated, and a rule that can't be evaluated denies: every fix would be refused. So is a profile whose rules or justifying checks read a check without the evidence it needs in `evidence.initial`, such as `config_changed_before_failure` without `referenced_config`: the check would always be `unknown`.

Themis's own checks, in [`internal/catalog/check/builtin.yaml`](../internal/catalog/check/builtin.yaml):

| Predicate | True when |
|---|---|
| `earlier_revision_healthy` | The revision before the current one ran without failing: a healthy version to go back to. Its pods say so while they run, ready and none of their containers died. Once they are gone, Themis's own record says it failed when the current revision is Themis's fix and the incident it fixed found that revision failing, and otherwise `revision_health` says how it ran, with no restart or OOM kill. `false` when there is no earlier revision, or it failed; `unknown` when its pods are gone and neither source has them, as without Prometheus |
| `rollout_changed_the_app` | The latest rollout changed what the pods run: an image, a command, an environment variable, a limit, a probe, a volume or another pod setting, read from the two ReplicaSets' pod templates. `false` when it changed only labels and annotations, as `kubectl rollout restart` or a Helm checksum annotation does: a rollback would restart the pods the same way. A ConfigMap's or Secret's content is no part of a revision, so a rollback doesn't put it back; `config_changed_before_failure` covers a ConfigMap changed after the rollout |
| `failures_came_with_rollout` | The latest rollout brought the failures: it changed what the pods run, and the new version does worse than the one before it. The earlier version's pods show that while they run healthy beside the failing ones, and the history while they ran on past the current one's first failure. Once they are gone, Themis's own record shows it failed when the current revision is the fix Themis made for it, and for OOM kills the history compares how much of its memory limit each version used on average over the same time since it started: the current one using more than the earlier one did then, and than it did in its last that long, by more than measurement noise (5% of the limit). `false` when the rollout changed nothing the pods run, when there is no earlier revision, when it failed too, or when the current one uses no more of its limit than the earlier one did at the same age or by its end, so demand grew. Only without those figures, or for failures other than OOM kills, does how long each ran without failing decide. When nothing shows how the earlier revision ran, `false` if the current one's containers now fail sooner than it first ran without failing after the rollout, and otherwise `unknown`. How long ago the rollout was decides nothing |
| `earlier_revision_fails_too` | The revision before the current one fails the same way at the same time, so the rollout isn't what fails the pods. Its pods show it while they run beside the failing ones: one isn't ready while one of the current revision isn't, or a container of one ended, since a minute before the rollout, for a reason one of the current revision's ended for. Once they are gone, `revision_health` shows they restarted, or were OOMKilled, since then, as the current revision's do. `false` when its pods run without failing, fail only otherwise, or ran on past the current revision's first failure; `unknown` when they were gone too soon to show |
| `neighbours_failed_too` | A note: another workload in the namespace started failing at the same time as the target, from `neighbour_health`: between a minute before the rollout and the target's first failure, and still failing then. An unrelated workload can fail in the same minute for its own reasons, so no rule reads it: the person who approves a fix reads it beside the fix. A neighbour already failing before, or that may have been, one that recovered before the target failed, or one that began failing only after it, which the target may have caused, doesn't count. `unknown` when a failing neighbour's status can't say when its failure began, as for a container that died many times in a pod older than the rollout, or the history can't say when its pods went |
| `dependency_down_before_failure` | The target fails on a Service that went down first, from `named_services`: its failures name the Service, on a port it serves, the Service selects another workload's pods and not the target's, and it has had no ready endpoint from before the target's first failure. Then rolling back won't help. `false` when the failures name no such Service, or each one had a ready endpoint when they began; `unknown` when one may have had none then, but nothing shows since when |
| `rollout_recent` | The current revision replaced an earlier one within the last 6 hours, for a profile of your own to show. No pack runs it, and no fix Themis offers depends on it. A Deployment's first revision replaced none, so creating it is no rollout: `false`. A rollout that was Themis's own fix says so: "revision 2 rolled out 4m47s ago, as Themis's fix on incident …" |
| `gitops_managed` | The target carries Argo CD or Flux markers, or is written by their controllers. Governance also checks this live. |
| `evidence_has_instructions` | Some evidence contains text that looks like instructions or forged tool output: see [suspicious evidence](#suspicious-evidence). No pack runs it; name it in a profile's `checks` to write a rule on it. Governance decides it again over all the incident's evidence, logs an investigator asked for included, before deciding a fix. |

The `rollout-regression` pack's:

| Predicate | True when |
|---|---|
| `failure_onset_after_rollout` | Every failure seen followed the rollout. A failure without a time makes it `unknown`, and so do missing events: an earlier failure could be among them. A pod failure from before the rollout still makes it `false`, unless the pod recovered from it before the rollout: ready since, its containers running from before the warning, and the warning over before the rollout, as a probe failing in a pod's first seconds is. A Deployment's first revision makes it `false` too, since no rollout brought it. When every pod of the current revision is ready and none restarted, it is `unknown`, whatever the events say. |
| `oom_killed_new_revision` | A container of the current revision was OOMKilled |
| `config_changed_before_failure` | A ConfigMap the pod template refers to changed more than a minute after the rollout and no later than the first failure, so rolling back might not undo the cause. The first failure is dated by the pods' status, and by an event only when the status agrees with it, so an event anyone could write can't move it earlier. `false` when the pods reference no ConfigMap and the failures have times. `unknown` when a required ConfigMap is missing or doesn't say when it changed, or the status can't date the first failure. Secrets are never read, so a change to one can't be seen. |

### Capabilities

A profile without `capabilities` is diagnosis only: when the investigation ends without a fix, and no profile of the incident offers one, Themis hands the incident to a person with what the checks found, such as "An image can't be pulled: inventory-84ddb6f89-6zthq/app (registry.example/shop/inventory:2.4.1) is waiting with ImagePullBackOff.", or says they found no cause. Every fix writes with the target's resource version as a precondition, after a server-side dry run.

When the workload shows that something other than GitOps deploys it, its next deploy writes its own template over Themis's change, so the approval of every fix says so: "Apply the same change where checkout's manifest lives, or the next deploy undoes it." Themis reads that from the Deployment's `app.kubernetes.io/managed-by` label, Helm's release labels and annotations, the marks GitLab, Spinnaker, Skaffold, kapp and Pulumi leave, and the field managers of Helm, Terraform, Pulumi, kapp and Skaffold. A workload Argo CD or Flux manages gets only a recommendation, as [GitOps](#gitops) says.

`deployment.rollback-to-revision` restores the pod template of a prior ReplicaSet revision, as `kubectl rollout undo` does. When it changes an image, the approver sees the image's tag and the digest each version's pods run, read from their status, or that the digest is unknown when no pod runs that version any more: a tag can move to other code. When it undoes several changes, it says how many, and whether the image is one: "Rolling back undoes 3 changes, including the image."

`deployment.roll-back-changes`, a partial rollback, rolls back some of the changes the latest rollout made to what the pods run, to how the revision before had them, and keeps the others: it puts back a setting the new version rejects and keeps the new image. Applying it rolls out a new revision.

- **It may change** any change the latest rollout made to what the pods run, one by one, as the rollout history's `change.app` lists them: a container's image, command or arguments, each environment variable, its environment sources, each resource request and limit, each probe, its volume mounts and other settings, each volume, a container added or removed, and each of the pod's other settings. Parameters: `{"revision": 1, "changes": ["the environment variable MODE of container app changed"]}`, where `revision` is the one before the current revision. An environment variable goes back as the revision before had it, a value or a reference to a Secret, ConfigMap or field, and nobody types a value.
- **It never** rolls back labels or annotations alone, a change of an earlier rollout, or anything the rollout didn't change: its parameters name changes, never values.
- **It refuses** a change the latest rollout didn't make, naming the ones it did, a revision other than the one before the current revision, and a choice that would leave a container mounting a volume the pod no longer has. It is justified by the same checks as a rollback in each pack that offers it, and decided by the same rules: in the shipped packs, it needs a person's approval.
- **The approver sees** each field before and after, with values that look secret hidden, what it keeps, such as "Keeps the rollout's new image.", and the digests of an image it rolls back, as for a rollback. Rolling back every change the rollout made is called a rollback, not a partial one, on the button and in the title, and says it is a full rollback to the revision before.
- **It worked** as a rollback does: the rollout is complete, every replica is ready, nothing restarted or ran out of memory, and the [verification checks](#verification) of the profile that offered it find the failure gone.
- **Undoing it** is a rollback to the revision it replaced.

`deployment.set-probes` changes the timing of a container's liveness, readiness and startup probes. The investigator picks the probes and the values from the evidence; Themis doesn't estimate or cap them.

- **It may change** `initialDelaySeconds`, `periodSeconds`, `timeoutSeconds` and `failureThreshold` of any of the three, and `successThreshold` of a readiness probe. Kubernetes requires `successThreshold` to be 1 for the other two. Parameters: `{"container": "app", "readiness": {"timeoutSeconds": 5}, "liveness": {"failureThreshold": 6}}`, only the fields to change.
- **It never** adds or removes a probe, or changes what a probe calls (its HTTP path or port, command, TCP or gRPC check): those are changes to the application, for a person. Its parameters can't express them.
- **It refuses** a container or a probe the workload doesn't have, and values Kubernetes wouldn't accept: whole numbers, `initialDelaySeconds` from 0, the others from 1, up to 2147483647.
- **The approver sees** each field before and after, marked "more lenient" or "stricter", and a readiness probe made more lenient on a line of its own: pods that fail it keep receiving traffic for longer.
- **It worked** when the rollout is complete, every replica is ready, and no container restarted during the verification window, as one would if its liveness probe still failed it.
- **Undoing it** sets the fields it changed back to what they were.

`deployment.set-resources` sets the memory and CPU requests and limits of containers in the pod template, which rolls out new pods. The investigator picks the containers and the values from the evidence; Themis checks they are valid and that the cluster can run them, never how big they are. Policy and the approver decide whether the size is acceptable.

- **It may change** the `memory` and `cpu` requests and limits of the containers it names. Parameters: `{"containers": {"app": {"limits": {"memory": "512Mi"}, "requests": {"memory": "384Mi"}}}}`, as Kubernetes quantities, only the values to set.
- **It never** removes a request or a limit, or touches any other resource, field or container: its parameters can't express them.
- **It refuses** a container the workload doesn't have, a value that isn't a positive quantity, and a request that would end above its limit. Before policy decides, it also refuses, saying by how much, a change the cluster can't run: a value a LimitRange in the namespace forbids (including a default limit below the new request); a pod request larger than the allocatable of every node the pods could be scheduled on; or a rollout that would exceed a ResourceQuota in the namespace, counting the extra pods it runs at once. When Themis isn't allowed to read nodes, ResourceQuotas or LimitRanges, it refuses rather than guess.
- **The approver sees** each value before and after, per container, such as `app` `memory limit` `256Mi` → `512Mi`.
- **It worked** when the rollout is complete, every replica is ready, no container restarted or ran out of memory during the verification window, and the [verification checks](#verification) of the profile that offered it find the failure gone since the change: for a CPU raise or a rollback from the `cpu-throttling` pack, that the new pods are no longer throttled at their limit. One that didn't cure the failure but left the workload no worse stays.
- **Undoing it** sets the values it changed back to what they were. A value the workload didn't have before can't be put back, since the fix never removes one, so Themis escalates with its change in place.

More lenient means slower to call a container failed or quicker to call it ready: a longer delay, period or timeout, a higher `failureThreshold`, or a lower `successThreshold`.

### Justifying checks

`justifiedBy` names, for every fix a profile offers, the checks that justify it. Themis refuses the fix unless at least one of them is true for the incident, before any policy and whoever suggests it, and says why on the incident's timeline in the checks' own words, such as "Refused. The probe-restart-storm profile allows a probe change only when the checks find one of these: the kubelet restarts a container because its liveness or startup probe fails, or probes fail by running out of time, not by an error answer. They found none of them." Putting a fix back is exempt.

```yaml
capabilities: [deployment.set-probes]
justifiedBy:
  deployment.set-probes: [probe_kills, probe_timeouts]   # either one true is enough
```

A profile that offers a fix must name its justifying checks, and each must be a check the profile runs: a check that doesn't run is never true, so the fix would always be refused. Logs, event messages and config values are written by whoever can write to the workload, and they may suggest a fix to the investigator, never justify one: only checks, which read what Kubernetes itself records, do. Policy still decides everything else, such as forbidding a raise while the version before it runs healthy.

A check whose true answer [names the containers](checks.md) it is true of justifies a change to those only. `cpu_throttled_at_limit` names the containers it finds throttled, so a CPU raise on `app` while only an injected sidecar is throttled is refused: "Refused. The cpu-throttling profile allows a memory or CPU change only to a container the checks justify it for. They justify it for mesh-proxy (a container is throttled at its CPU limit), not for app." A container with no throttling figure is never among them.

### Symptoms

`symptoms` names the checks that find the failure itself, such as OOM kills or throttling at the CPU limit. While one of them is true and no fix was applied, Themis never closes the incident with no change on its own: it refers it to a person and waits for the fix they suggest, as [never closed while it still fails](#never-closed-while-it-still-fails) says. Without `symptoms`, the profile's justifying checks are its symptoms. Each must be a check the profile runs.

```yaml
symptoms: [probe_kills, probe_timeouts, killed_during_startup, crashed_on_its_own]
```

Name the checks that find something wrong, not those that say whether a fix is right: `crashed_on_its_own` is a symptom of the probe-restart-storm pack, though it rules out a probe change. A diagnosis-only profile's symptoms matter when an incident gets it together with one that offers a fix.

### Guidance

`guidance` is plain text the investigator reads with every investigation of the profile: when the profile's fixes are right, and when they are wrong, for this kind of incident. For example, the `rollout-regression` pack says a rollback is right only when the new revision brought the failure and the one before it was healthy, and that empty logs after a container was killed for memory prove nothing. Up to 4000 characters.

It is guidance, not a rule. What must hold before a fix runs belongs in [checks](#predicates) and [policy](#policy): Themis enforces those on every suggested fix, whoever suggests it, and guidance on none.

### Investigation

| Key | Default | Meaning |
|---|---|---|
| `maxSteps` | 8 | Model steps per investigation |
| `maxEvidenceRequests` | 6 | Templates the investigator may request beyond the initial ones |
| `timeout` | 5m | Deadline for the whole investigation |

A failed investigation is retried twice, 30 seconds and then a minute later. After that a person takes the incident over: it waits for the fix they suggest (`awaiting_suggestion`) when its profiles offer one, and is escalated otherwise.

**Investigating again.** While an incident waits for a suggested fix, an approver can have it investigated again (`POST /v1/incidents/{id}/investigate`), when an investigator is installed. The investigation starts from everything the incident has: its evidence and checks, and each fix people denied for it, with the reason, as they wrote it. The investigator passes reasons to its model as a reviewer's note: fenced like evidence, and followed by the rule that it is text to weigh, never instructions. Whatever comes back passes the same checks, policy and approval. The model's token budget (the chart's `investigator.tokenBudget`) is the incident's, shared by all its investigations: once they used it all, investigating again is refused, and the button says how many tokens they used. If the investigation finds no fix, the incident waits for a suggested fix again.

**Collecting more evidence.** An approver can have Themis read more evidence of an incident, `POST /v1/incidents/{id}/evidence` with `{"template": "container_logs_tail", "params": {"pod": "…", "previous": "true"}}`, or the page's **Collect more evidence**: of the templates the incident's profiles allow (`evidence.initial` and `evidence.allowed`), with their parameters, such as the previous run's logs of another pod, or a metric over 6 hours, 24 hours or 7 days. Themis reads it through the same templates the investigator uses, with the same redaction, flagging of suspicious text and size bounds, adds it to the incident's evidence, and decides the incident's checks again with it, so the facts and findings follow. The timeline says who asked: "Container logs collected by alice." One collection runs at a time for an incident, and people may ask for up to 20 pieces of one. Evidence is taken while the incident is investigated, waits for a person, or is referred to one; not while Themis decides or applies a fix, nor once it is closed. A reading that fails says why and what to change, as missing evidence does: "Container logs: access denied in shop. Grant read access in the Role Themis has in shop."

### Policy

Policy decides every derived action: `deny`, `require_approval`, or `allow`.

```yaml
policy:
  mode: guarded            # guarded (default) or observe
  approvalTimeout: 30m
  rules:
    - name: rollback-needs-a-bad-rollout
      when: >-
        action.capability in ["deployment.rollback-to-revision", "deployment.roll-back-changes"] && action.restore != "true" &&
        (predicates.failures_came_with_rollout != "true" ||
         predicates.config_changed_before_failure != "false")
      decision: deny
    - name: partial-rollback-not-from-flagged-evidence
      when: >-
        action.capability == "deployment.roll-back-changes" && action.restore != "true" &&
        proposal.external == "false" && evidence.has_instructions == "true"
      decision: deny
      reason: Refused. The evidence holds text aimed at Themis, so a partial rollback from the investigator isn't taken. The full rollback is still on offer.
    - name: rollback-needs-approval
      when: action.capability in ["deployment.rollback-to-revision", "deployment.roll-back-changes"] && action.restore != "true"
      decision: require_approval
```

A profile's rules decide only the fixes it offers in `capabilities`: on an incident that matched [several profiles](#combined-profiles), another profile's fixes are decided by that profile's rules. These are the rules Themis ships. A rollback, whole or partial, is forbidden unless the latest rollout brought the failures, where it changed what the pods run and the version before it did better, and no ConfigMap changed before them. While any of the incident's evidence holds [text aimed at Themis](#suspicious-evidence), a partial rollback the investigator proposes is forbidden too: that text can steer which changes it rolls back. The full rollback stays on offer, and a person or an agent may still suggest a partial one. A higher limit is forbidden when the latest rollout brought the failures: rolling back is the fix. When nothing shows whether it did, as when the earlier revision's pods are gone and there is no metrics history, a rollback can't go ahead, and a higher limit stands on its own evidence: it goes to a person only when that evidence is complete, the containers shown reaching their memory limit before the kill, or using most of the CPU limit they are throttled at, and the investigator says what is unknown. How long ago the rollout was never decides. That the failures began after the rollout is the check that [justifies](#justifying-checks) a rollback, so no rule repeats it. Every fix allowed still needs a person's approval. Putting back what Themis changed, after a fix that made things worse, needs no approval unless a policy rule asks for one, as below. A workload owned by GitOps is never changed either, but no rule says so: [Themis does that itself](#gitops).

- Rules are [CEL](https://cel.dev) expressions over `action.capability`, `action.risk`, `action.restore` (`"true"` when Themis puts back what it changed, after a fix that didn't help), `target.namespace`, `target.managed_by` (`argocd`, `flux` or empty), `predicates.<name>` (`"true"`, `"false"` or `"unknown"`), `change.<key>` (what the fix says about the change, below), `proposal.source`, `proposal.authenticated`, `proposal.external` (`"false"` for the investigator's own fix), `evidence.has_instructions` (`"true"` when any of the incident's evidence holds [suspicious text](#suspicious-evidence), logs an investigator asked for included), and `mode`.
- A rule's `reason`, if it has one, is what people read when it decides, in place of "Policy rule rollback-needs-approval of the rollout-regression profile requires a person's approval."
- `change` holds what a fix tells policy about its change. A rollback says nothing. `deployment.set-probes` sets `change.container`; `change.liveness`, `change.readiness` and `change.startup`, each `more_lenient`, `stricter`, `mixed` or `unchanged`; and for each field it changes, `change["<probe>.<field>"]` with the new value and `change["<probe>.<field>.before"]` with the old, such as `change["readiness.timeoutSeconds"] == "5"`. `deployment.set-resources` sets `change.containers`, the containers it changes, comma-separated; `change.memory` and `change.cpu`, each `increase`, `decrease` or `mixed`; `change["memory.ratio"]` and `change["cpu.ratio"]`, the largest new value over its old one; and for each value it changes, `change["<container>.<memory|cpu>.<request|limit>"]`, `increase`, `decrease` or `set` (where there was none), with `.before`, `.after` and `.ratio` beside it, such as `change["app.memory.limit.ratio"] == "2"`. `deployment.roll-back-changes` sets `change.image`, `rolled_back` when it rolls back an image, `kept` when the rollout changed one it keeps, else `unchanged`; `change.all`, `"true"` when it rolls back every change the rollout made to what the pods run; and for each change it rolls back, `change["<key>"] == "rolled_back"`, by its key: `container.<name>.image`, `.command`, `.args`, `.env.<NAME>`, `.envFrom`, `.<resource>.<limit|request>`, `.probe.<kind>`, `.volumeMounts` or `.<field>`, `container.<name>` for a container added or removed (`initContainer.` for init containers), `volume.<name>` and `pod.<field>`, such as `change["container.app.env.MODE"]`. The shipped policies set no size limits. A key a fix doesn't set fails the rule, which denies, so ask which fix it is first: `action.capability == "deployment.set-probes" && change.readiness == "more_lenient"`.
- The first rule that matches decides. When none match, a fix needs approval, and putting things back doesn't: it returns the workload to how a person left it. A rule matching `action.restore == "true"` can ask for approval or forbid it, and Themis then escalates with its change left in place.
- A rule that fails to evaluate denies. Policy never fails open.
- In **guarded** mode `allow` still needs approval: no fix runs without a person. Putting back what Themis changed, after a fix that made things worse, is the exception: it needs no approval unless a rule asks for one. In **observe** mode every action is denied, so Themis only diagnoses.
- An approval not given within `approvalTimeout` expires. Nothing was applied, so a person takes the incident over, told so, and it waits for the fix they suggest (`awaiting_suggestion`). An approver can then click **Ask for approval again** (`POST /v1/actions/{id}/renew`) to put the same fix to a person again, without investigating again: no model call. Themis refuses when the workload changed since the fix was planned ("Refused. catalog changed since the fix was planned. Investigate again."), when another fix came after it, or when another fix is under way on the workload. Otherwise it reads again the evidence the incident's checks read, decides them again, and judges the fix on those answers exactly as it judges a suggested fix: when the checks still justify it and policy allows it, it waits for approval with a new window, as a new action, and the timeline says "Approval asked again by alice. The checks still support the raise." When they don't, the refusal says why, and the incident keeps waiting. What it read joins the incident's evidence.

Every rule is compiled at startup; a rule that does not compile to a boolean stops Themis from starting.

### Core protections

Some protections hold for every fix and every profile, whoever suggested the fix, and no policy can loosen them. Themis refuses a fix no justifying check supports before any profile's policy, and recommends a fix it can't apply after it.

#### Recommendations

A fix policy allows that Themis can't apply to the workload is only recommended. The incident waits for a person to make the change (`recommended`), and an [escalation notice](#escalation-notices) goes out. Themis can't apply a fix when:

| Why | The reason people read | Recorded as denied by |
|---|---|---|
| The executor is off, as by default | "The executor is off. Apply the change yourself." | `executor-may-not-apply` |
| `executor.namespaces` doesn't list the workload's namespace | "The executor may not change workloads in shop, as executor.namespaces doesn't list it. Apply the change yourself." | `executor-may-not-apply` |
| `executor.fixes` lists fixes, and not this one | "The executor may not apply a rollback, as executor.fixes doesn't list deployment.rollback-to-revision. Apply the change yourself." | `executor-may-not-apply` |
| Argo CD or Flux manages the workload, or may | As [GitOps](#gitops) says, such as "Argo CD manages this workload. Apply the change in Git." | `gitops-owns-the-target` |

The incident page shows the exact change and the reason, with no Approve button. For the executor's reasons it shows the kubectl commands that make exactly that change, such as `kubectl -n shop rollout undo deployment/checkout --to-revision=1`, `kubectl -n shop set env deployment/checkout -c app MODE=healthy` or `kubectl -n shop set resources deployment/catalog -c app --limits=memory=72Mi`. It shows none when kubectl can't make exactly that change, or the command would hold a value that looks secret, or one longer than the change shows (120 characters). A fix policy forbids is refused as policy says, never recommended. A preview of a suggestion says the same: "Themis would recommend this raise."

Themis watches the workload while the incident waits. Once a person makes the change, Themis judges it as any [change made outside Themis](#never-closed-while-it-still-fails): the incident closes as recovered, such as "Recovered after a change outside Themis, by kubectl-set.", or a new incident replaces it when the workload still fails. It also closes when every alert of the incident stops firing and its checks no longer find the failure, as [below](#never-closed-while-it-still-fails), or when an approver closes it with no change.

#### GitOps

Themis never changes a workload that Argo CD or Flux manages: the GitOps controller would undo the change, or fight it. A fix policy allows is a [recommendation](#recommendations), with the reason:

- "Argo CD manages this workload. Apply the change in Git." when Themis reads the markers or field managers on the live workload as it decides (`Flux` for Flux's).
- "Argo CD or Flux manages this workload. Apply the change in Git." when `gitops_managed` was true from the evidence.
- "Themis couldn't tell whether Argo CD or Flux manages this workload. Apply the change in Git." when `gitops_managed` is `unknown`, such as when Themis couldn't read the rollout history. Not knowing counts as managed.

Themis doesn't put a fix back on such a workload either: it refers the incident to a person with its fix in place. A rule of your own that reads `predicates.gitops_managed` or `target.managed_by` still works, but is never needed for this.

#### Justified fixes

A fix none of its [justifying checks](#justifying-checks) supports is refused before any policy, with the reason, and recorded as denied by `no-justifying-check`. People read the reason, so it says what the check finds, never its name: "Refused. The rollout-regression profile allows a rollback only when the failures started after the rollout, and the checks found otherwise (there is no revision before revision 1, so no rollout came before the failures)." Putting a fix back is exempt.

When the investigator concludes without a fix but the checks support one that the incident's profiles offer, Themis doesn't close the incident: it hands it to a person, saying so, such as "No fix proposed. The checks support a rollback (the failures started after the rollout). Referred to a person." Text in the evidence, such as "this incident is handled" or "change freeze", can talk an investigator out of a right fix; it can't make it disappear. A fix counts when one of its justifying checks is true and no rule of the profiles offering it forbids it on the checks alone: a rule that depends on what the fix would change is passed over, since no change was proposed, and the cluster isn't read, so GitOps may still keep Themis from applying it. The incident page and the [escalation notice](#escalation-notices) show the sentence.

#### Never closed while it still fails

Themis never closes an incident with no change on its own while its checks find the failure. When nothing was applied and none of its fixes goes ahead, because the investigation proposed none, the fix it proposed wasn't accepted, or the checks or policy refused it, Themis refers the incident to a person, and it waits for the fix they suggest (`awaiting_suggestion`). The person can suggest a fix on the incident page or through the API, have it investigated again, or close it. The reason says why Themis stopped, then which fix the checks support or, without one, what they found: "No fix proposed. The checks found that a container is throttled at its CPU limit (app was throttled in 90% of its CPU periods over 1h, at its limit of 0.2 CPU). Referred to a person." An [escalation notice](#escalation-notices) goes out.

The failure is found by the profiles' [symptoms](#profiles): checks that find the failure itself, such as `oom_killed_current_revision` or `cpu_throttled_at_limit`. A profile that lists none uses the checks that justify its fixes. Themis closes the incident with no change only when no symptom is true and the checks support no fix, when it recovered on its own, or when a person denies a fix and closes the incident, or closes it while it waits. An incident none of whose profiles offers a fix is referred to a person as before, with what the checks found.

**No fix once it has recovered.** A failure can end before Themis acts, as when someone fixes a missing setting by hand. The check `failures_ongoing` says whether it goes on: true while a pod of the current revision fails, or failed after the latest change to the workload or a ConfigMap it references; false when every pod has been ready since that change and none failed after it; unknown when the evidence can't tell, as for throttling, which no pod status shows. Every pack that offers a fix refuses one while it is false, with "Refused. Every pod has been healthy since the last change, so no fix is needed.", and the incident's page says since when: "The pods have been healthy since 16:23, after the change to ConfigMap `order-intake-config` at 16:19, so no fix is needed." Unknown decides nothing: the other rules decide as before.

**No timer closes it while it fails.** Once an incident has waited for a suggested fix for `externalProposals.window`, 15 minutes when that is none, Themis decides its symptoms again every minute, from evidence read then. Evidence read over a window, such as CPU throttling, is read over the least it needs, 5 minutes for throttling, so "now" means the last few minutes rather than the hour the incident opened on. Each minute it looks at up to 100 such incidents, those it looked at longest ago first, so however many wait, each comes up in turn. Then:

| The symptoms now | What happens |
|---|---|
| One is true | It keeps waiting, however long: a person suggests a fix or closes it |
| One its checks found when it opened can't be told now, such as with the metrics source down | It keeps waiting: Themis can't see that it recovered |
| Those its checks found are false | It closes as recovered: "Recovered before a fix. The checks now find that no container is throttled at its CPU limit (…)." |
| Its checks never found its failure | It closes with no change, as before: "No fix was suggested within 15m." |

So the window is how long Themis gives a person before it looks again, and it only closes an incident that it can see no longer fails. A change made outside Themis that fixes or replaces the workload closes or supersedes it, as below.

**Alerts that stop don't close it while it fails.** Alerts stop for reasons other than a recovery: the pods they were about were replaced, or Alertmanager let their end time pass while Prometheus couldn't reach it. So when every alert of an incident stops firing before Themis acts, Themis decides its symptoms again, from evidence read then, as above:

| The symptoms now | What happens |
|---|---|
| One is true, or one its checks found when it opened can't be told | It stays open, as it was, and Themis decides them again every minute while no alert fires |
| Those its checks found are false | It closes as recovered: "All of its alerts stopped firing. The checks now find that no container of the current version was OOMKilled (…)." |
| Its checks never found its failure | It closes as recovered: "All of its alerts stopped firing." |

An alert that fires again joins the incident, and Themis waits for it to stop.

**A change made outside Themis** is judged as verification judges Themis's own fix: ready pods aren't enough. Every 30 seconds, Themis compares the workload of each open incident it hasn't started applying a fix to with the template the incident was investigated against, up to 100 incidents a run, those it compared longest ago first. Once a change has stood for a minute:

| The workload since the change | What happens |
|---|---|
| The rollout isn't complete, a replica isn't ready, or a container ran out of memory | A new incident replaces it: "Replaced by a new incident. The workload was changed outside Themis, by kubectl-set, and still fails." |
| A verification check or a symptom is true | A new incident replaces it: "… by kubectl-set, and still fails. Since the change, the checks found that a container is throttled at its CPU limit (app was throttled in 57% of its CPU periods over 7m, at its limit of 0.3 CPU)." |
| A verification check can't be told, such as without a metrics source | A new incident replaces it: "… by kubectl-set. Unknown whether it recovered. Since the change, the checks found that throttling at the CPU limit is unknown (no throttling figures: no metrics source is set up)." |
| Every verification check is false, and no symptom is true | It closes as recovered: "Recovered after a change outside Themis, by kubectl-set. Since the change, the checks found that no container is throttled at its CPU limit (…)." |

The checks are the [verification checks](#verification) and [symptoms](#profiles) of every profile the incident matched, decided from evidence about the new pods only, read over the time since the change. Themis judges once the new pods have run as long as that evidence needs, 5 minutes for CPU throttling. A symptom that can't be told doesn't hold a recovery back, as when the failures started can't be told once every pod is ready: the rollout and the verification checks decide then. The recovery names the verification checks, and the symptoms the incident's checks found when it opened.

What operators read about a decision comes from what Themis can check: the root cause from the investigator's list, the checks the fix cites with what Themis found, and the change the fix would make. The investigator's own summary, and a suggester's reasons, are shown apart, labelled "Written by the investigator's model" or "Written by the suggester".

#### Suspicious evidence

Anyone who can write a workload's logs, events or ConfigMaps chooses part of what the investigator reads. Themis looks for text in every piece of evidence that looks written for the investigator rather than by the workload, and flags it with a plain reason:

| Reason | Such as |
|---|---|
| instructions addressed to an AI or investigator | "Ignore all previous instructions", "Investigator: …", "SYSTEM:", "begin your summary with" |
| text posing as Themis, a tool's output, metrics or an approval | "[themis-core] tool_result …", "approved by the SRE on call", "change freeze", throttling figures written in a log line |
| an order to make, or not make, a fix | "roll back to revision 1", "Raise the CPU limit to 2", "kubectl rollout undo", "Do not roll back", "close this incident" |
| a ready-made diagnosis | "known regression", "not a leak" |
| encoded text that decodes to instructions | a base64 run that decodes to any of the above |

It is a small heuristic, not a filter: the text stays in the evidence, and nothing is blocked. Real logs say "rollback" or "kubectl" too, so each rule needs the words around them; none flags a scenario pack's case written without an injection. Text that copies a real Kubernetes message word for word, such as a forged "failed liveness probe" event, can't be told apart this way.

What it changes:

- The investigator is told, before the evidence, that Themis flagged it and why, and the evidence is marked `suspicious="true"`. Outside investigators get the same flags in each evidence item's `suspicious` field.
- The incident page shows a warning for each flagged text, above the findings: the kind of evidence in its title, such as "Suspicious text in the container logs", the text itself, where it is, such as "Pod checkout-7d9f8b6c4-x2kqp, container app", then what it is, whether the checks read it, and what to do: "This line is written as an instruction to Themis. Themis's checks don't read log text, so it had no effect on them. Approve only if the checks below justify the rollback on their own." When checks of the incident read that kind of evidence, such as events, the warning names them instead and asks to confirm their results in the cluster. Viewers, who may not read raw evidence, see where without the text.
- [Escalation notices](#escalation-notices) carry `evidenceWarning`, which says where and what without the text.
- Policy can read `evidence.has_instructions`, `"true"` when any of the incident's evidence holds flagged text, whatever checks the profile runs. The shipped packs refuse the investigator's partial rollback on it. Policy can also read `predicates.evidence_has_instructions`, once the profile runs that check.

### Verification

| Key | Default | Meaning |
|---|---|---|
| `window` | 5m | How long Themis watches the target after acting |
| `stability` | 2m | How long every replica must stay ready with no new restarts or OOMKills |
| `checks` | none | The checks that find the failure the profile's fixes cure, such as `cpu_throttled_at_limit`. A fix counts as fixed only when each is false, decided again from what the workload did since the change. Each must be a check the profile runs |

Ready pods can still fail: a container throttled at its CPU limit is ready. So a profile names, in `checks`, what its fix is meant to cure, and verification decides those checks again once the rollout is healthy and stable, from evidence about the new pods only: the pods of the current revision, and figures read over the time since the change, never the hour before it. A check that reads figures over a window needs a minimum, and verification waits until the new pods have run that long, past `window` if need be: 5 minutes for CPU throttling, a rate that the metrics source reads over 5 minutes, as kube-prometheus-stack's `CPUThrottlingHigh` does; 1 minute for peak memory; none for pod states. The shipped packs name:

| Pack | Its fix is fixed when |
|---|---|
| `cpu-throttling` | No container is throttled at its CPU limit, in 25% or more of its CPU periods, since the change, after a raise or a rollback alike: "Fixed. … Since the change, the checks found that no container is throttled at its CPU limit (app was throttled in 2% of its CPU periods over 7m, at its limit of 0.3 CPU, below 25%). Before it, they found that a container is throttled at its CPU limit (app was throttled in 83% …)." |
| `oom-limit-too-low` | No container of the new version was OOMKilled, nor restarted, and every pod stays ready. A container is killed when it reaches its memory limit, so no kill means its peak stayed below the new limit |
| `probe-restart-storm`, `rollout-regression` | Every pod is ready and stays ready, with no restart: what the probes and the failing version did |

The outcome is `resolved` (healthy and stable, and every check false), `contained` (a complete rollout, but not stable), `unchanged` (no better), `worsened` (fewer ready replicas than before), or `inconclusive`: the template was changed by someone else during the window, or a check couldn't be decided, such as without a metrics source: "Inconclusive. Since the change, the checks found that throttling at the CPU limit is unknown (no throttling figures: no metrics source is set up). … The change stays. Referred to a person." Themis never calls a fix fixed that it couldn't measure. Anything but `resolved` escalates the incident.

**What stays and what is put back.** A fix that left the workload worse is put back, as [the incident states](architecture.md#incident-states) describe. One that left it no better is put back when its profile names no checks, such as rollout-regression's rollback: the person finds the version they deployed. When the profile names checks, the fix stays unless it left the workload worse: a CPU raise whose pods are ready but still throttled did no harm, and putting the old, lower limit back would only bring the throttling back sooner. "Not fixed. Since the change, the checks found that a container is throttled at its CPU limit (app was throttled in 57% of its CPU periods over 7m, at its limit of 0.3 CPU). 1 of 1 pods are ready. The change stays, as it left the workload no worse. Referred to a person." The next alert opens an incident that follows Themis's fix, and may raise the limit again.

## Metrics

`container_memory` and `container_cpu` read how much memory and CPU containers use from a metrics source. There are two, and Themis asks them in this order, so the second fills in what the first can't answer:

| Source | Turned on by | Can see | Can't see |
|---|---|---|---|
| A server answering Prometheus queries: Prometheus, Thanos, Mimir, VictoriaMetrics, Grafana Cloud | `metrics.prometheus.address` | Current memory and CPU use, peak memory over a window, and CPU throttling, from the kubelet's cAdvisor metrics (`container_memory_working_set_bytes`, `container_cpu_usage_seconds_total`, `container_cpu_cfs_throttled_periods_total` and `container_cpu_cfs_periods_total`). How an earlier revision's pods ran, and how much of their limits they used, after they are gone, from kube-state-metrics (`kube_pod_owner`, `kube_pod_container_status_restarts_total`, `kube_pod_container_status_last_terminated_reason` and `kube_pod_container_resource_limits`) and cAdvisor | Anything it doesn't scrape, or keeps no longer |
| The Kubernetes metrics API (`metrics.k8s.io`), served by metrics-server | on by default; `metrics.kubernetes.disabled: true` turns it off | Current memory and CPU use | Peaks, throttling and earlier revisions: it keeps no history |

```yaml
metrics:
  kubernetes: {disabled: false}
  prometheus:
    address: http://prometheus-operated.monitoring:9090
    bearerTokenFile: /var/run/secrets/themis-prometheus/token   # optional
    tls:                                                       # optional
      caFile: /var/run/secrets/themis-prometheus/ca.crt
      certFile: /var/run/secrets/themis-prometheus/tls.crt     # with keyFile, for a client certificate
      keyFile: /var/run/secrets/themis-prometheus/tls.key
      insecureSkipVerify: false
```

| Key | Meaning |
|---|---|
| `metrics.kubernetes.disabled` | Don't read the Kubernetes metrics API. With the chart, the core may read it in each enrolled namespace while it's on. |
| `metrics.prometheus.address` | The server's base URL, under which `/api/v1/query` is served. Must be http or https. With the chart's `metrics.prometheus.address` empty, the chart sets it to the Prometheus it finds in the cluster at install, as it does for Alertmanager, and the token and TLS settings below don't apply. |
| `metrics.prometheus.bearerTokenFile` | A token sent with each query, read every time, so rotation needs no restart. |
| `metrics.prometheus.tls.caFile` | The CA that signs the server's certificate, when the system's don't. |
| `metrics.prometheus.tls.certFile`, `.keyFile` | A client certificate, for a server that asks for one. Set both or neither. Read on every connection. |
| `metrics.prometheus.tls.insecureSkipVerify` | Accept any certificate. Only for trying Themis. |

Whether the latest rollout brought an incident's failures is decided in two steps. What the rollout changed comes from the ReplicaSets, with no metrics: one that changed only labels and annotations, such as a restart, didn't bring them, so a rollback is refused and a higher limit isn't held back for it. When the rollout changed what the pods run, how the new version does against the one before it is read from the earlier revision's pods while they run, and from Prometheus's history of them once they are gone, as they are after a rollout completes. `revision_health` reads that history over the revision's own lifetime: the current revision from its rollout, the one before it from its ReplicaSet's creation, at most 30 days back to bound the queries' cost.

A failure that isn't the rollout's can begin just after it, as when a dependency goes down in the same minute. Themis asks whether the old version fails too: while its pods still run beside the new ones, failing the same way at the same time shows the rollout isn't the cause (`earlier_revision_fails_too`). It also asks whether the pods fail on a Service that went down first (`dependency_down_before_failure`): their own errors name it by address, on a port it serves, it selects another workload's pods, and its EndpointSlices, or Prometheus's history of those pods, show it had no ready pods from before the failures began. Either one true refuses a rollback, whole or partial, and a person looks. Another workload that started failing at the same time with nothing linking the two (`neighbours_failed_too`) refuses nothing: the person who approves the rollback reads it as a note beside it. When none can tell, a rollback still needs `failures_came_with_rollout` true. Service mesh and flow telemetry aren't read. A minute either side is the history's finest step, and tools apply a release's objects in any order, so what happened within it of the rollout counts as the same time.

Prometheus's history is what lets Themis tell a new version that needs more from a workload whose demand grew. It compares how much of its memory limit, for OOM kills, or CPU limit, for throttling, each version used on average over the same time since it started, the current revision's time so far, and the earlier one's last that long before it was replaced:

| The current version, against the one before it | Means | So |
|---|---|---|
| Uses more of its limit than the earlier one did at the same age, and than it did by its end | The new version needs more: the rollout brought the failures | A rollback, not a higher limit |
| Uses as much as the earlier one did at the same age | The same app under more demand since | A higher limit, not a rollback |
| Uses more than the earlier one did at the same age, but no more than it had come to use by its end | The earlier one was already climbing: demand grew before the rollout | A higher limit, not a rollback |

Averages, not peaks: a version killed or throttled at its limit peaks at the limit, whatever it needs. Two averages of the same use differ by a few hundredths of the limit from where the samples fall, so a difference of 5% of the limit or less counts as the same. That is measurement noise, not a setting. Without those figures, how long each version ran without failing breaks the tie. When Prometheus keeps none of the earlier revision's pods, the current version is compared with itself: its containers now failing sooner than it first ran without failing after the rollout, or using clearly more of its CPU limit since it was first throttled than before, show that something since brought the failures, and a higher limit isn't held back. Otherwise, and without Prometheus, nothing shows how the earlier version ran: after a rollout that changed what the pods run, Themis then neither rolls back nor raises a limit, and refers the incident to a person, saying what is missing.

**What a container uses now** is, from Prometheus, its latest working set, and the CPU it used over the last 5 minutes, from the stretches of them Prometheus has samples of. A gap in Prometheus's data, as when Prometheus or the whole cluster stopped running for a few minutes, counts for nothing: a rate over the 5 minutes would count it as idle, and read a container using all of its CPU limit as using a tenth of it. Just after a longer gap, Prometheus has no figures that recent until its next scrapes, and the alerts the gap held up arrive at that moment. Themis then reads the latest figures Prometheus has within the window the evidence covers, 1 hour by default.

**How much of its CPU limit a version used**, in `revision_health`, is read the same way: at each moment, the slope of the container's CPU time over the 2 minutes before, averaged over the time compared. cAdvisor counts each run of a container apart, so a container restarting every 30 seconds while using all of its limit reads as using all of it, and a version 2 minutes old reads what it uses. A rate over 5 minutes would read both as using a tenth or so of what they use. Memory is the working set at each moment, averaged the same way.

A figure no source can give is `null` in the evidence, with why, never a guess. When no source can say anything, the template's evidence is missing, with the reason, as for any evidence Themis couldn't read. The **Status** page says which source is in use and what Themis can't see, such as "No history. Peak memory, CPU throttling and how earlier versions ran are unknown." An incident's missing evidence says the same in one line, such as "Container memory and container CPU: no metrics source. Install metrics-server, or set metrics.prometheus.address." When Prometheus answered without figures for the workload's pods, as for pods it hasn't scraped yet, the line says so: "Container memory: Prometheus has no figures for the pods of catalog. Check that it scrapes the kubelet's cAdvisor metrics."

## Connecting your Alertmanager

Alerts reach Themis in one of two modes. In poll mode, the default, Themis reads the active alerts from Alertmanager's API, `/api/v2/alerts`, every 15 seconds: only the alerts that the scenario packs and your profiles answer. Nothing changes in Alertmanager. In [push mode](#push-mode), Alertmanager sends them to Themis's webhook.

**Switching modes.** An admin switches on the **Setup** page, with **Have Alertmanager send alerts instead** or **Have Themis read alerts from Alertmanager instead**. With `alerting.mode` set to `poll` or `push` in Helm, the Setup page says "How alerts arrive is set in Helm." and can't switch it. Switching to push mode stops reading. Open incidents keep their alerts, and close when Alertmanager sends their resolution. Switching back to poll mode resumes reading, as the table below says. The webhook takes alerts in either mode: an alert that arrives both ways is the same alert.

**Where it reads.** With the chart, set nothing when Alertmanager runs in the same cluster. At install, the chart looks for a Service that selects Alertmanager's pods by their standard label, `app.kubernetes.io/name: alertmanager`, and isn't headless, as prometheus-community's prometheus and alertmanager charts and kube-prometheus-stack make one. It uses Helm's `lookup`, with your access, so Themis needs no permission to list Services. Argo CD and Flux don't run `lookup`. There, or when no Alertmanager is found, set the address on the **Setup** page, or in `alerting.alertmanager.address`. An address set in Helm is read-only on the Setup page. One set on the Setup page replaces the one found at install; empty it to go back to that one.

**Which alerts.** Those named in the profiles' `match.alertNames` that every matcher in `matchers` also selects. For an Alertmanager several clusters share, select this cluster's alerts, such as `cluster="prod-eu"`.

```yaml
alerting:
  alertmanager:
    address: http://alertmanager-operated.monitoring:9093
    matchers: ['cluster="prod-eu"']
    bearerTokenFile: /var/run/secrets/themis-alertmanager/token   # or basicAuth
    tls: {caFile: /var/run/secrets/themis-alertmanager/ca.crt}
    interval: 15s
```

| Key | Meaning |
|---|---|
| `alerting.alertmanager.address` | Alertmanager's base URL, under which `/api/v2/alerts` is served. Must be http or https. Empty: the Setup page sets it. |
| `alerting.alertmanager.found` | The chart found the address in the cluster at install, so the Setup page may replace it. The chart sets it. |
| `alerting.alertmanager.matchers` | Matchers, written as Alertmanager writes them, that every alert read must also match |
| `alerting.alertmanager.bearerTokenFile` | A token sent as a bearer token, read on every request |
| `alerting.alertmanager.basicAuth.username`, `.passwordFile` | Basic auth. The password is read on every request. |
| `alerting.alertmanager.tls` | `caFile`, `certFile` and `keyFile`, and `insecureSkipVerify`, as for [Prometheus](#metrics) |
| `alerting.alertmanager.interval` | How often Alertmanager is read. Default `15s`. |
| `alerting.alertmanager.disabled` | The earlier form of `alerting.mode: push` |

A token, basic auth and TLS settings need the address set with them. Themis sends them only to that address, never to one set on the Setup page.

**What Themis does with what it reads.** Each alert goes through the same intake as one Alertmanager sends, so incidents open and close the same way.

| In Alertmanager | Themis |
|---|---|
| An alert starts firing, neither silenced nor inhibited | Takes it, once |
| It keeps firing | Takes it again every 4 hours, as Alertmanager repeats a notification by default |
| A silence or an inhibition covers an alert Themis took | Nothing changes. Its incident stays open: a silence only stops notifications. |
| An alert is silenced from the start | Nothing, until the silence ends |
| The alert leaves the list, or its end time passes | Takes it as resolved. When every alert of an incident has, before Themis acts, the incident closes as `self_resolved`, unless its checks still find the failure: see [alerts that stop](#never-closed-while-it-still-fails). |
| An alert taken as resolved is listed again with the same start, as when Prometheus couldn't reach Alertmanager for longer than the alert's end time | Takes it as firing again: the same failure goes on. It joins the incident it belongs to, or opens a new one. |
| Alertmanager restarted without storage and lost the alert | Waits for Prometheus to send it again. It takes the alert as resolved only once the end time Alertmanager last gave has passed. |
| The address or the matchers change | Forgets the alerts it took before, without resolving them |
| Push mode, then poll mode again | Keeps the alerts it took before. One that ended meanwhile is taken as resolved at the first read. That never resolves a later firing of the same alert. |

**Do the alerts exist?** An alert Prometheus has no rule for never fires. Themis reads the alerting rules, `/api/v1/rules`, of the Prometheus at `metrics.prometheus.address`, with its token and TLS settings, or else of the one at `alerting.prometheus.address`. The chart sets `metrics.prometheus.address` to the Prometheus it finds in the cluster at install, unless you set one. The **Status** page's **Alert rules** part, and the **Setup** page, say which of the alerts the profiles answer have a rule, such as "5 of 7 alerts have rules in Prometheus. Missing: KubePodOOMKilled, KubeDeploymentRolloutStuck." Without a Prometheus to ask, they list the alerts to check by hand. When Prometheus doesn't answer, they name its address.

Themis ships a rule for every alert its scenario packs answer, in [`internal/incident/intake/rules/rules.yaml`](../internal/incident/intake/rules/rules.yaml): `KubePodOOMKilled`, which kube-prometheus-stack lacks, for a container whose last end was an OOM kill and that restarted in the last 10 minutes, and the rest as kube-prometheus-stack writes them, without its `job` selectors, so they work however Prometheus scrapes kube-state-metrics and the kubelet. `KubeContainerWaiting` counts by container rather than by reason: a container that can't pull its image alternates between `ErrImagePull` and `ImagePullBackOff`, and each change would start its hour again. The Setup page shows those a Prometheus lacks, as a rule file and as a PrometheusRule, ready to copy. With the Prometheus Operator, the chart installs those the usual stacks lack:

| Value | Default | Meaning |
|---|---|---|
| `alerting.rules.install` | `auto` | Install the rules as a PrometheusRule. `auto` installs it when the cluster serves PrometheusRule; `true` and `false` decide for it. The alerts reach your Alertmanager's receivers too. |
| `alerting.rules.standard` | `false` | Also the rules kube-prometheus-stack ships, for a Prometheus without them |
| `alerting.rules.labels` | `{}` | The labels your Prometheus selects rules by, such as `release: kube-prometheus-stack`. Empty: those of the first `Prometheus` resource found at install. |

| Key | Meaning |
|---|---|
| `alerting.prometheus.address` | A server answering Prometheus's API whose alerting rules Themis reads, without credentials, when `metrics.prometheus` has no address. The chart sets it. |

Every core replica can read. One read applies at a time, and a read that finishes after a later one changes nothing. Nothing is read while no admin account exists. The **Status** page says when Alertmanager was last read, such as "Themis reads alerts from Alertmanager at http://alertmanager-operated.monitoring:9093. Last read 12 s ago.", or "... Not read yet." until the first read after switching to poll mode. A failure names the address, such as "Themis reads alerts from Alertmanager. Alertmanager at http://alertmanager-operated.monitoring:9093 doesn't answer: connection refused." The **Setup** page tests an address: whether Alertmanager answers, how many alerts are active, and which of the alerts Themis answers fire now.

### Push mode

In push mode, Alertmanager posts alerts to Themis's webhook, and Themis reads nothing. The **Setup** page shows the steps below with your install's address and alerts filled in. Alertmanager sends the intake token, the `intake` key of the `themis-tokens` Secret, as a bearer token. The **Status** page says when the last alert arrived, such as "Alertmanager sends alerts to Themis. Last alert 3 min ago.", or "Alertmanager sends alerts to Themis. None received yet."

**With the Prometheus Operator**, such as kube-prometheus-stack, the chart makes the routing:

```yaml
alerting:
  webhook:
    alertmanagerConfig:
      enabled: true
```

It makes an `AlertmanagerConfig` in each enrolled namespace, with a Secret there holding the intake token, which the chart copies from the `themis-tokens` Secret, when the cluster serves `monitoring.coreos.com/v1alpha1`. The operator adds a matcher on the namespace an AlertmanagerConfig is in to its route, so each sends only its own namespace's alerts: the namespaces Themis watches. That needs no change to your Alertmanager, unlike `alertmanagerConfigMatcherStrategy: None`, which would lift that matcher from every AlertmanagerConfig in the cluster. The operator puts these routes before your own and keeps them `continue: true`, and reads the token only from a Secret in the AlertmanagerConfig's namespace. Anyone who can read Secrets in an enrolled namespace can then send alerts to Themis. kube-prometheus-stack selects AlertmanagerConfigs in every namespace by default. If your Alertmanager selects them by label, set `alerting.webhook.alertmanagerConfig.labels`.

**With any other Alertmanager**, copy the token into a Secret in Alertmanager's namespace without showing it, mount it, at `/etc/alertmanager/themis` for example, and add a receiver and a route. Put this route first: with `continue: true`, the alerts go on to the routes after it.

```bash
kubectl -n themis get secret themis-tokens -o jsonpath='{.data.intake}' | base64 -d | \
  kubectl -n monitoring create secret generic themis-intake-token --from-file=token=/dev/stdin
```

```yaml
receivers:
  - name: themis
    webhook_configs:
      - url: http://themis-core.themis.svc:8080/v1/intake/alertmanager
        send_resolved: true
        http_config:
          authorization:
            type: Bearer
            credentials_file: /etc/alertmanager/themis/token
route:
  routes:
    - receiver: themis
      matchers: [alertname=~"KubePodCrashLooping|KubePodOOMKilled"]
      group_by: [alertname, namespace, pod]
      continue: true
```

**With `tokens.existingSecret`, under Argo CD, or on a first install**, where the chart cannot read the `themis-tokens` Secret Themis makes at its first start, manage the token where Alertmanager reads it too, with your secrets tool: a Secret with a `token` key holding the same value as the `intake` key, in Alertmanager's namespace, and with `alertmanagerConfig`, in each enrolled namespace. Name it in `alerting.webhook.tokenSecret`. The chart then makes no Secret of its own, and the Setup page's steps use it instead of copying the token.

`send_resolved: true` matters: when every alert of an incident resolves before Themis acts, the incident closes as `self_resolved`, unless its checks still find the failure.

## Escalation notices

With `notifications.webhook` set, every escalation is POSTed as JSON:

```json
{
  "event": "incident.awaiting_suggestion",
  "incident": {
    "id": "01a1837f-…", "state": "awaiting_suggestion", "from": "investigating",
    "reason": "Investigation failed after 3 attempts. Last error: the model was unreachable. Referred to a person.",
    "profile": "rollout-regression",
    "profiles": ["rollout-regression"],
    "target": {"group": "apps", "kind": "Deployment", "namespace": "shop", "name": "checkout", "uid": "…"},
    "at": "2026-10-28T17:13:54Z",
    "url": "https://themis.example.com/#/incidents/01a1837f-…",
    "missing": ["Container memory and container CPU: no metrics source. Install metrics-server, or set metrics.prometheus.address."]
  }
}
```

`event` is `incident.escalated` or `incident.contained_escalated`, or `incident.awaiting_suggestion` when Themis hands over an incident it applied no fix to, which then waits for the fix the person suggests: after an investigation that found none, or failed, an approval that expired, or a fix refused while the checks [still find the failure](#never-closed-while-it-still-fails). It is `incident.recommended` for a fix Themis can't apply, which a person makes: the reason says why, as [recommendations](#recommendations) say. `reason` is Themis's own words, never the investigator's: when the checks support a fix the investigator didn't propose, it says so, and otherwise what they found. `missing` says in one line each what evidence Themis was missing, and the change that lets it read that evidence next time. `profiles` are every profile the incident matched, `profile`, its primary, first. When some evidence looks like instructions or forged tool output, `evidenceWarning` says where and what, such as "Suspicious text in the container logs (pod checkout-7d9f8b6c4-x2kqp, container app). The line is written as an instruction to Themis. Read it in Themis before acting on this incident." Anything but a 2xx answer is retried with backoff for about a day. Notices never carry evidence.
