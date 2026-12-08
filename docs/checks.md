# Writing a check

A check decides one fact from the evidence: `true`, `false` or `unknown`. It is a short YAML definition with [CEL](https://cel.dev) expressions; no Go. Checks live in the [scenario packs](scenarios.md), each in its pack's `checks.yaml`, such as [`scenarios/rollout-regression/checks.yaml`](../scenarios/rollout-regression/checks.yaml), compiled into the binary. Themis has its own too, in [`internal/catalog/check/builtin.yaml`](../internal/catalog/check/builtin.yaml): `earlier_revision_healthy`, whether a healthy version before the current one is there to go back to; `rollout_changed_the_app`, whether the latest rollout changed what the pods run, or only their labels and annotations; `failures_came_with_rollout`, whether the latest rollout brought the failures: it changed what the pods run, and the new version does worse than the one before it, from that one's pods or the metrics history, or, with nothing of that one, the new version's containers now fail sooner than it first ran without failing, so something since brought them; `earlier_revision_fails_too`, whether the version before the current one fails the same way at the same time, so the rollout isn't what fails the pods; `neighbours_failed_too`, whether another workload in the namespace started failing at the same time, a note for the person who approves a fix and never a reason to refuse one; `dependency_down_before_failure`, whether a Service the target's own failures name, on a port it serves and selecting another workload's pods, had no ready pods from before the failures began, so rolling back won't help; `failures_ongoing`, whether the failure goes on: a pod of the current revision fails now, or failed after the latest change to the workload or its ConfigMaps, which every pack that offers a fix reads to [refuse one once it has recovered](configuration.md#never-closed-while-it-still-fails); `gitops_managed`, which its [GitOps protection](configuration.md#gitops) reads; `evidence_has_instructions`, for policy to read about [suspicious evidence](configuration.md#suspicious-evidence); and `rollout_recent`, for an operator's own profiles to show, which no pack runs. Every pack may run them, and none may define a check of the same name. Every check is compiled when Themis starts, and one that doesn't compile stops it with a message naming the check.

This is one of them:

```yaml
- name: oom_killed_new_revision
  version: "1"
  description: The new version runs out of memory
  topic: OOM kills in the new version
  whenFalse: The new version doesn't run out of memory
  reads: [pod_states]
  let:
    pods: pod_states.pods.filter(p, p.revision == current_revision)
    killed: >-
      pods.map(p,
        p.containers
          .filter(c, [c.state, c.lastTermination].exists(s, s != null && s.reason == "OOMKilled"))
          .map(c, p.name + "/" + c.name)
      ).flatten()
  answers:
    - when: size(killed) > 0
      answer: true
      reason: ${killed[0]} of revision ${current_revision} was OOMKilled
      cite: [ids.pod_states]
    - when: size(pods) == 0
      answer: unknown
      reason: no pods of the current revision
    - answer: false
      reason: none of the ${size(pods)} pods of revision ${current_revision} was OOMKilled
      cite: [ids.pod_states]
```

| Field | Meaning |
|---|---|
| `name` | How policy (`predicates.<name>`), profiles and investigators refer to it. Lowercase letters, digits and `_`. |
| `version` | Changes when its meaning changes, so a recorded answer says which version gave it. |
| `description` | What the check finds when it is true, in plain words. Investigators and the UI show it. |
| `whenFalse` | Optional. What the check finds when it is false, in plain words, such as "Not managed by Argo CD or Flux". The UI shows it instead of the description followed by "no". |
| `topic` | Optional. What the check is about, in a few words, such as "Peak memory use". The UI says "Peak memory use: unknown" rather than repeating the description. |
| `availability` | Optional. `true` for a check that says only whether figures other checks need are there, such as `throttling_data_available`. The UI shows it once, as where those figures come from, never as for or against a fix. |
| `note` | Optional. `true` for a check whose true answer is a hint, not a reason, such as `neighbours_failed_too`: the UI shows its `fact` as a note beside the fix a person approves, never as for or against it. Themis refuses to start when a policy rule or `justifiedBy` reads it, so a hint never refuses or justifies a fix. |
| `reads` | The evidence templates it reads. |
| `let` | Optional named expressions the answers share. Each is worked out once, when an answer first uses it. |
| `answers` | Tried in order: the first whose `when` holds decides. The last has no `when`, and answers when none did. |
| `answers[].answer` | `true`, `false` or `unknown`. |
| `answers[].reason` | Why, in plain words. `${expression}` puts in a value: times print as RFC 3339, durations to the second. |
| `answers[].cite` | Expressions for the IDs of the evidence the answer rests on, each an ID or a list of them. |
| `answers[].fact` | Optional. The answer as a sentence for the top of the incident's page, such as ``The `app` container of revision 2 was OOMKilled in its only pod, last at ${ended[0]}.`` The page cites what `cite` names. `${expression}` puts in a value: times print as RFC 3339, which the page shows in the reader's time zone, and durations as people say them, such as `3m10s` or `2h`. Text in backticks shows as a cluster value. It may read only what `reads` lists, and never makes the answer need more: an expression that fails leaves the fact out. Investigators never see it. |
| `answers[].headline` | Optional, for a check a profile names as a [symptom](scenarios.md): the failure in a few words, such as `${workload} runs out of memory.`, which titles the incident while nobody has proposed a fix. Written as `fact` is. |
| `answers[].containers` | Optional, for a `true` answer only. An expression for the names of the containers it is true of, a name or a list, such as `hot.map(c, c.name)` for the containers `cpu_throttled_at_limit` finds throttled. A check that justifies a fix then justifies a change to those containers only: Themis refuses a CPU raise on `app` while only an injected sidecar is throttled. An expression that fails, or names no container, makes the check `unknown`. |

**Event text alone never makes a check true.** Anyone who may create events in a namespace can write one that reads word for word like the kubelet's or the scheduler's. A check that decides from an event's message must also find what the event says in status that only Kubernetes' own components write in practice: a pod's container states and restart counts, its phase, or a Deployment's conditions. When the status doesn't show it, the check answers `unknown`, not `true`, and the policy treats `unknown` as not safe wherever that matters. An event may still make a check `false`, or `true` where `true` only makes the policy stricter, as `evidence_has_instructions` does.

Kubernetes keeps a repeated event once, with when it first and last happened and how many times. Compare the status with when it first happened. In a crash loop the same failure comes back after every restart, so its last time is often a failure or a kill the status can't show yet: the container is still stopping, or runs again.

| Check | The event | What has to show it too |
|---|---|---|
| `probe_kills` | `Killing`: failed liveness or startup probe | The container it names, in that pod of the current revision, restarted, and its last end, no earlier than the event's first kill, was a kill: exit code 137 or 143, not `OOMKilled` |
| `killed_during_startup` | `Killing`: failed startup probe | The same as `probe_kills`. Its other answer reads the pod's status, and a probe's answer from the container before the kill, such as an HTTP status code, only makes it `unknown` |
| `probe_timeouts` | `Unhealthy`: a probe timed out | A pod of the current revision that a failure names has a container that is running and isn't ready, or that the kubelet killed for a failing probe, as `probe_kills` requires, ending no earlier than the failure's first time: the kubelet probes only running containers. A probe that found nothing listening makes it false; a readiness probe that found nothing listening is left out only when it came after such a kill, while the container started again |
| `evicted_for_node_memory` | `Evicted`: the node was low on memory | The pod is still there and has failed |
| `scheduler_rejected_pods` | `FailedScheduling` | The pod is pending with no container statuses: no node took it |
| `volume_not_bound` | `FailedMount`, `FailedAttachVolume`, or `FailedScheduling` naming a volume | The pod is pending, with no container running |
| `quota_refused_pods` | `FailedCreate`: exceeded quota | The Deployment's `ReplicaFailure` condition is true, for `FailedCreate`, and names the quota |
| `failure_onset_after_rollout` | Any warning event, through `failures` | A pod of the current revision isn't ready, or a container of one restarted. A warning before the rollout is left out when its pod's status shows it recovered: ready, its containers running since before the warning, and the warning's last time before the rollout |
| `config_changed_before_failure` | Any warning event, through `first_failure` | The pod it names shows a failure in its status, and started no later than the event |

**Compare what the evidence shows, not a clock.** Whether a rollout brought the failures is never decided by how long ago it was, nor by timing alone: `failures_came_with_rollout` asks what the rollout changed, then compares how the two versions ran and how much of their limits they used at the same age, with how long each ran without failing only as a tiebreak, and is `unknown` when the evidence isn't there, so the policy leaves the fix to a person. When the metrics history has nothing of the version before it, the current version is compared with itself, before and since its first failure: its containers failing sooner now than it first ran without failing, as `failures_came_with_rollout` reads, or using clearly more of its CPU limit since it was first throttled, as `throttling_came_with_rollout` reads, show the same version needs more or meets something new. A check of your own should do the same.

**No thresholds that decide.** Compare two things the evidence shows, such as two versions' use of their limits, rather than one against a number of your choosing. Where measurement noise makes a tolerance unavoidable, name it in a `let`, keep it small, and say in a comment that it is noise: `failures_came_with_rollout` counts two averages within 5% of the limit as the same.

**Write a fact for the answers a person needs to see.** The incident's page opens with up to four facts, most important first: the symptoms the checks found, then the checks that justify a fix, then those the policy rules read, then the profile's other checks. A check that only says whether figures are there shows none, and the same sentence from two checks shows once. Without an investigator, the first symptom found that has a `headline` titles the incident.

**Missing evidence needs no answer.** When a template an answer reads has no evidence, the check stops there as `unknown`, with a reason such as "no pod states", and the gap that explains it is attached, as for every check.

## What the expressions see

| Variable | What it is |
|---|---|
| `<template>`, such as `pod_states` | The template's latest evidence, as its JSON, except that times are timestamps and a time or object that isn't known is `null` |
| `ids.<template>` | That evidence's ID, to cite |
| `now` | When the checks run |
| `current` | The current revision from `rollout_history`, or `null`. What it changed from `prior` is `rollout_history.change`: `app`, each change to what the pods run in plain words, and `metadata`, each change to their labels and annotations only |
| `prior` | The newest revision older than `current`, or `null`, as for a Deployment's first revision: there is nothing to go back to, and its creation is no rollout |
| `rollout_at` | When `current` rolled out: its ReplicaSet's creation, or a later template change that reused it. `null` when unknown |
| `current_revision` | The current revision's number: from `rollout_history`, or without it the newest revision among the pods |
| `failures` | Signs of trouble, in order: warning events about pods, then containers that died other than `Completed`. Each has `at` (`null` when unknown), `what` and `id` |
| `first_failure` | The earliest failure, dated by the pods' status: a container's last termination. A container that restarted more than once needs a warning event about its pod too, and the earlier of the two dates its failures. A pod that isn't ready for another reason is dated by a warning event about it. Only events from when the pod started count, and other events are left out. `null` when there is none, or one can't be dated and so could be earlier still |
| `suspicious_evidence` | Text in any evidence that looks written for the investigator, such as instructions or forged tool output, in collection order. Each has `id` and `template`, the evidence it is in, `reason` and `at`, where in it |
| `workload` | The name of the incident's workload, such as `checkout`, for `fact` and `headline` |
| `themis_fix` | Themis's own fix the target runs, from its record of an earlier incident, or `null` when it runs none: `incident`, `fix`, `done`, `appliedAt`, `replaced` (the revision it replaced), `outcome` (how its verification ended), `found` (each symptom that incident's checks found, with `check` and `reason`) and `id`, to cite. `null` is an answer, not missing evidence, so an answer that reads it needs nothing |

`current`, `prior` and `rollout_at` come from `rollout_history`, so an answer that uses them needs it. Besides standard CEL, the [lists](https://pkg.go.dev/github.com/google/cel-go/ext#Lists) and [strings](https://pkg.go.dev/github.com/google/cel-go/ext#Strings) extensions are there, such as `flatten()` and `sort()`. Each expression has a cost limit; one that goes over it, or fails, makes the check `unknown` with the error as its reason.
