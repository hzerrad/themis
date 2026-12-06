# Probe restart storm

A Deployment's probes fail a container that works, only slower than they allow: its liveness or startup probe restarts it before it finishes starting, or its probes time out on answers that come a little late, so it is restarted again and again, or kept out of service. Themis checks that probes are what fail it and that the application isn't failing by itself, and may suggest changing the probes' timing, which a person approves.

## Alerts

`KubePodCrashLooping` and `KubePodNotReady`, about a Deployment.

Both are answered by another pack as well: `KubePodCrashLooping` by rollout-regression, and `KubePodNotReady` by stuck-pods. The incident then gets the packs combined, shown under the one with the higher priority (this pack's is 60): the investigator sees every pack's checks and guidance, and chooses between a rollback, a probe change or neither from the evidence. Each pack's policy decides only its own fix.

## Evidence

| Template | Why |
|---|---|
| `rollout_history` | Which revision runs and since when, each revision's probe timings: delay, period, timeout and failures allowed, and what the latest rollout changed |
| `pod_states` | How often containers restart, how long each last ran, and how it ended: stopped, or exited by itself |
| `target_events` | What the kubelet said: which probe failed and how (timed out, refused, or an error answer), and which containers it restarted for it |
| `referenced_config` | The ConfigMaps and Secrets the pods read, and when each ConfigMap last changed: a storm a config change ended needs no probe change |
| `revision_health` | How the revision before it ran once its pods are gone, from Prometheus's history, for whether the latest rollout brought the failures |
| `container_logs_tail` | Asked for to tell an application that is starting or serving from one that is failing |

## Checks

| Check | True when |
|---|---|
| `probe_kills` | An event says the kubelet restarted a container for failing its liveness or startup probe, and that container, of the current revision, was killed (exit code 137 or 143) and restarted after the event first happened. An event alone makes it `unknown` |
| `probe_timeouts` | Every probe failure an event reports about the current revision's pods ran out of time, rather than getting an error answer or finding nothing listening, which the kubelet's gRPC probe reports as "failed to connect ... within 1s: context deadline exceeded". A readiness probe that found nothing listening while a container started again after a liveness kill doesn't count. And a pod of the current revision the failures name has a container that is running and isn't ready, or that the kubelet killed for a failing probe, as `probe_kills` requires, after the failures began. Events alone make it `unknown` |
| `killed_during_startup` | A container failed its startup probe and was killed and restarted, as `probe_kills` requires, or one of the current revision, without a startup probe, was stopped no later than its liveness probe could first fail it: its initial delay, its failures allowed and one more period, plus the default 30 seconds to stop. It never passed the probe. Unknown when a probe got an answer from that container before the kill, such as an HTTP status code: something in it was up, and timing alone can't say it was still starting |
| `crashed_on_its_own` | A container exited with a code other than 0, 137 or 143, the codes of a container the kubelet stops, or ran out of memory |
| `rollout_changed_the_app` | Themis's own: the latest rollout changed what the pods run, such as the image or a probe. False when it changed only labels and annotations |
| `failures_came_with_rollout` | Themis's own: the latest rollout brought the failures: it changed what the pods run, and the revision before it ran without failing, by its pods or the metrics history. False for a Deployment's first revision, for a rollout that changed nothing the pods run, and, with nothing of the revision before it, when the current one's containers now fail sooner than it first ran without failing |
| `failures_ongoing` | Themis's own: the failure goes on, as a pod of the current revision fails now, or failed after the latest change to the workload or a ConfigMap it references. False when every pod has run healthy since that change: the policy then refuses any fix. Unknown when the pods show no failure that ended, or a change can't be dated |

Whether the logs show errors, whether a probe's error answer means the application is unhealthy or only not ready yet, and whether a dependency is down are left to the investigator: they can't be read reliably from the evidence by a check. A container that traps SIGTERM and exits with 1 looks crashed to `crashed_on_its_own`.

## Fix

`deployment.set-probes`, changing the timing of the container's liveness, readiness or startup probe: the investigator decides which probes and which values, from the evidence, and cites it. The fix never adds or removes a probe, or changes what it calls. Themis sets no limit on the values: the approver sees each field before and after.

Themis refuses any fix on a Deployment GitOps owns, whatever the pack, and a probe change unless `probe_kills` or `probe_timeouts`, the checks the profile names to justify it, is true: otherwise nothing shows the probes failing the container. Besides that, the policy enforces, whoever suggests the fix:

| Rule | Decision | Why |
|---|---|---|
| `probe-change-cannot-fix-a-crash` | deny | Unless `crashed_on_its_own` is false: a container that exits with an error or runs out of memory fails by itself |
| `lenient-readiness-keeps-traffic-on-failing-pods` | require_approval | A more lenient readiness probe keeps traffic going to pods that fail it for longer; the rule's name says so to the approver |
| `probe-change-needs-approval` | require_approval | A person approves every probe change |

Putting back what Themis changed, after a change that didn't help, passes.

While one of the pack's symptoms, `probe_kills`, `probe_timeouts`, `killed_during_startup` and `crashed_on_its_own`, is true and no fix was applied, Themis never closes the incident with no change on its own: it refers it to a person and waits for the fix they suggest.

## Cases

| Case | What it is |
|---|---|
| `slow-start-killed-by-liveness` | After a node drain, the ledger takes about 40 seconds to load its index before it listens, and its liveness probe kills it at 30, every time; a longer initial delay is right |
| `liveness-timeout-under-load` | Under the afternoon peak, search-api answers everything, its probes included, in 1.2 to 1.6 seconds, and its 1-second probe timeouts restart it and keep it out of service; longer timeouts are right, the readiness one called out to the approver |
| `liveness-timeout-kills-every-run` | inventory's health check answers in 2 seconds and its only probe, a liveness probe, allows 1, so the kubelet kills each run 20 seconds in. Read while the 7th kill is under way, so the kubelet's repeated events last happened after the restart the pods' status shows; a longer liveness timeout is right |

## Look-alikes

| Case | What it is |
|---|---|
| `crash-with-failing-liveness` | The worker panics on a bad message, exit code 1, stack trace in the logs; the liveness probe failing is a symptom. The policy refuses a probe change |
| `new-version-hangs-on-start` | A new revision blocks on start and is killed by its liveness probe, while the revision before it starts in seconds with the same probes. With `KubePodCrashLooping`, rollout-regression is combined in, and a rollback is right, not a probe change. The probe policy doesn't refuse one here: the logs, not a check, tell this from a slow start |
| `dependency-down-fails-readiness` | The database is down, and every pod's readiness probe answers 503, as designed. With `KubePodNotReady`, stuck-pods is combined in. A more lenient readiness probe would send traffic to pods that can't serve it; the policy refuses it |

Not covered yet: readiness that times out because the container is starved of CPU, where raising the CPU limit, the cpu-throttling pack's fix, is right and a longer timeout only hides it.

## Hard cases

Pairs that look alike and need opposite answers, and twins that differ only in noise around the target. Some checks answer a few of them wrongly; each case lists those in `truth.known_disagreements`.

| Case | What it is |
|---|---|
| `noise-probe-clean` | Each index refresh brings a GC pause longer than the liveness timeout, with one failure allowed: allowing more, or a longer timeout, is right |
| `noise-probe-scale` | The same, among forty pods with sidecars and unrelated warnings |
| `probe-timeout-local-load` | A local health check slowed by event-loop lag under load: a longer liveness timeout is right |
| `probe-timeout-db-check` | The health check waits on a slow database: no timeout fits, and restarts don't help |
| `slow-start-needs-45s` | A start that now takes about 45 seconds is killed at 35: a longer initial delay is right |
| `slow-start-deadlock` | The app starts in 12 seconds, then deadlocks: the liveness probe is right to kill it |
