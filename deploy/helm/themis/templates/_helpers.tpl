{{- define "themis.name" -}}{{ .Release.Name }}{{- end }}

{{- define "themis.labels" -}}
app.kubernetes.io/part-of: themis
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "themis.selector" -}}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{- define "themis.image" -}}
{{- $repo := .root.Values.image.repository -}}
{{- if $repo }}{{ $repo }}/{{ end }}themis-{{ .component }}:{{ .root.Values.image.tag }}
{{- end }}

{{- define "themis.databaseSecret" -}}
{{- .Values.database.existingSecret | default (printf "%s-database" .Release.Name) -}}
{{- end }}

{{- define "themis.securityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
runAsNonRoot: true
capabilities:
  drop: [ALL]
seccompProfile:
  type: RuntimeDefault
{{- end }}

{{/* OTLP export, when an endpoint is set; without one, nothing is traced. */}}
{{- define "themis.otlpEnv" -}}
{{- with .Values.telemetry.otlp.endpoint }}
- {name: OTEL_EXPORTER_OTLP_ENDPOINT, value: {{ . | quote }}}
- {name: OTEL_EXPORTER_OTLP_PROTOCOL, value: {{ $.Values.telemetry.otlp.protocol | quote }}}
{{- end }}
{{- end }}

{{/*
Annotations of the pre-upgrade hook that updates the CRDs. Argo CD skips it:
it would run it before the CRDs exist, on the first sync too, and Argo CD
applies the chart's CRDs itself on every sync.
*/}}
{{- define "themis.crdHook" -}}
argocd.argoproj.io/hook: Skip
helm.sh/hook: pre-upgrade
helm.sh/hook-weight: "{{ . }}"
helm.sh/hook-delete-policy: before-hook-creation,hook-succeeded
{{- end }}

{{/*
Whether the investigator is installed: only when investigator.enabled is
true.
*/}}
{{- define "themis.investigatorEnabled" -}}
{{- if eq (toString (.Values.investigator | default dict).enabled) "true" }}true{{ end -}}
{{- end }}

{{/*
The namespaces the executor may change, as JSON: executor.namespaces, each
also enrolled. The executor is refused without them.
*/}}
{{- define "themis.executorNamespaces" -}}
{{- $namespaces := (.Values.executor.namespaces | default list) | uniq -}}
{{- if not $namespaces -}}
{{- fail "executor.namespaces is empty. List the namespaces Themis may change, such as --set executor.namespaces='{shop}'." -}}
{{- end -}}
{{- range $namespaces -}}
{{- if not (has . $.Values.enrolledNamespaces) -}}
{{- fail (printf "executor.namespaces lists %s, which isn't in enrolledNamespaces. Add it to enrolledNamespaces, or remove it from executor.namespaces." .) -}}
{{- end -}}
{{- end -}}
{{- toJson $namespaces -}}
{{- end }}

{{/*
The API the investigator speaks: openai, the default, or anthropic, which has
its own address.
*/}}
{{- define "themis.modelProvider" -}}
{{- $provider := (((.Values.investigator | default dict).model | default dict).provider | default "openai" | toString | trim | lower) -}}
{{- if not (has $provider (list "openai" "anthropic")) -}}
{{- fail (printf "investigator.model.provider must be openai or anthropic, not %q." $provider) -}}
{{- end -}}
{{- $provider -}}
{{- end }}

{{/*
The ports the investigator may reach the model on, as a list for its
NetworkPolicy: investigator.egressPorts when set. Otherwise the port
investigator.model.baseURL names, 80 for http:// without one, and 443 for the
rest: https://, Anthropic's API, or an address set on the Setup page.
*/}}
{{- define "themis.modelEgressPorts" -}}
{{- $investigator := .Values.investigator | default dict -}}
{{- $ports := $investigator.egressPorts | default list -}}
{{- if not (kindIs "slice" $ports) }}{{ $ports = list $ports }}{{ end -}}
{{- if not $ports -}}
{{- $port := "443" -}}
{{- with ((($investigator.model | default dict).baseURL) | default "" | toString | trim) -}}
{{- $url := urlParse . -}}
{{- if eq (lower $url.scheme) "http" }}{{ $port = "80" }}{{ end -}}
{{- with regexFind ":[0-9]+$" $url.host }}{{ $port = trimPrefix ":" . }}{{ end -}}
{{- end -}}
{{- $ports = list $port -}}
{{- end -}}
[
{{- range $i, $p := $ports -}}
{{- if not (regexMatch "^[0-9]+$" (toString $p)) -}}
{{- fail (printf "investigator.egressPorts must list port numbers, such as [11434], not %v." $p) -}}
{{- end -}}
{{- if $i }}, {{ end }}{port: {{ $p }}, protocol: TCP}
{{- end -}}
]
{{- end }}

{{/*
Whether the core reads the Kubernetes metrics API. Values from before
metrics.kubernetes existed, kept with --reuse-values, have no such key, so a
missing key means on.
*/}}
{{- define "themis.metricsAPIEnabled" -}}
{{- $api := (.Values.metrics | default dict).kubernetes | default dict -}}
{{- if not (and (hasKey $api "enabled") (eq (toString $api.enabled) "false")) }}true{{ end -}}
{{- end }}

{{/*
The alerting.alertmanager values, as JSON. Values from before they existed,
kept with --reuse-values, have none.
*/}}
{{- define "themis.alertmanagerValues" -}}
{{- (.Values.alerting | default dict).alertmanager | default dict | toJson -}}
{{- end }}

{{/*
The alerts mode Helm fixes: poll, push, or empty, which starts in poll mode
and lets the Setup page switch it. alerting.alertmanager.enabled=false, from
earlier charts, means push.
*/}}
{{- define "themis.alertsMode" -}}
{{- $mode := toString ((.Values.alerting | default dict).mode | default "") -}}
{{- $am := include "themis.alertmanagerValues" . | fromJson -}}
{{- $off := and (hasKey $am "enabled") (eq (toString $am.enabled) "false") -}}
{{- if not (has $mode (list "" "poll" "push")) }}
{{- fail (printf "alerting.mode must be poll or push, or empty, got %q." $mode) }}
{{- end }}
{{- if and $off (eq $mode "poll") }}
{{- fail "alerting.alertmanager.enabled=false means push mode, and alerting.mode is poll. Set only alerting.mode." }}
{{- end }}
{{- if $off }}push{{ else }}{{ $mode }}{{ end -}}
{{- end }}

{{/*
Whether the core may read Alertmanager: unless Helm fixes push mode.
*/}}
{{- define "themis.alertmanagerEnabled" -}}
{{- if ne (include "themis.alertsMode" .) "push" }}true{{ end -}}
{{- end }}

{{/*
A Service in the cluster, found at install with Helm's lookup: the first, by
namespace and name, that selects pods by the standard label
app.kubernetes.io/name set to .name and isn't headless, as
prometheus-community's prometheus and alertmanager charts and
kube-prometheus-stack make one for Alertmanager and Prometheus. Its port
named http or http-web, as those charts name it, or else .port. Empty when
there is none, and under helm template, Argo CD or Flux, where lookup finds
nothing. It uses the installer's access, never Themis's.
*/}}
{{- define "themis.findService" -}}
{{- $want := .name -}}
{{- $fallback := int .port -}}
{{- $found := "" -}}
{{- range (lookup "v1" "Service" "" "").items | default list -}}
{{- $selector := .spec.selector | default dict -}}
{{- if and (not $found) (eq (toString (get $selector "app.kubernetes.io/name")) $want) (ne (toString .spec.clusterIP) "None") -}}
{{- $port := 0 -}}
{{- range .spec.ports -}}
{{- if and (not $port) (has (toString .name) (list "http" "http-web")) }}{{ $port = int .port }}{{ end -}}
{{- end -}}
{{- range .spec.ports -}}
{{- if and (not $port) (eq (int .port) $fallback) }}{{ $port = $fallback }}{{ end -}}
{{- end -}}
{{- if $port }}{{ $found = printf "http://%s.%s.svc:%d" .metadata.name .metadata.namespace $port }}{{ end -}}
{{- end -}}
{{- end -}}
{{- $found -}}
{{- end }}

{{/*
An Alertmanager in the cluster, found at install.
*/}}
{{- define "themis.alertmanagerFound" -}}
{{- include "themis.findService" (dict "name" "alertmanager" "port" 9093) -}}
{{- end }}

{{/*
A Prometheus in the cluster, found at install, when metrics.prometheus has no
address.
*/}}
{{- define "themis.prometheusFound" -}}
{{- if not ((.Values.metrics | default dict).prometheus | default dict).address -}}
{{- include "themis.findService" (dict "name" "prometheus" "port" 9090) -}}
{{- end -}}
{{- end }}

{{/*
The Prometheus the core reads containers' memory and CPU from, and whose
alerting rules it checks: the one set, or the one found.
*/}}
{{- define "themis.prometheusAddress" -}}
{{- ((.Values.metrics | default dict).prometheus | default dict).address | default (include "themis.prometheusFound" .) -}}
{{- end }}

{{/*
The alerting.rules values, as JSON. Values from before they existed, kept
with --reuse-values, have none.
*/}}
{{- define "themis.rulesValues" -}}
{{- (.Values.alerting | default dict).rules | default dict | toJson -}}
{{- end }}

{{/*
How alerting.rules.install is set: true, false or auto. Values from before
auto existed, kept with --reuse-values, keep their true or false; a missing
key means auto.
*/}}
{{- define "themis.rulesInstall" -}}
{{- $rules := include "themis.rulesValues" . | fromJson -}}
{{- $install := "auto" -}}
{{- if hasKey $rules "install" }}{{ $install = toString $rules.install | lower }}{{ end -}}
{{- if not (has $install (list "true" "false" "auto")) -}}
{{- fail (printf "alerting.rules.install must be true, false or auto, not %q." $install) -}}
{{- end -}}
{{- $install -}}
{{- end }}

{{/*
Whether the chart installs the PrometheusRule of the alerting rules: the
cluster serves PrometheusRule, and alerting.rules.install is true or auto.
*/}}
{{- define "themis.rulesInstalled" -}}
{{- if and (ne (include "themis.rulesInstall" .) "false") (.Capabilities.APIVersions.Has "monitoring.coreos.com/v1/PrometheusRule") }}true{{ end -}}
{{- end }}

{{/*
The labels of the PrometheusRule of the alerting rules: those set, or else
those the first Prometheus Operator Prometheus found selects rules by.
*/}}
{{- define "themis.ruleLabels" -}}
{{- $rules := include "themis.rulesValues" . | fromJson -}}
{{- $labels := $rules.labels | default dict -}}
{{- if not $labels -}}
{{- range (lookup "monitoring.coreos.com/v1" "Prometheus" "" "").items | default list -}}
{{- if not $labels -}}
{{- $labels = ((.spec | default dict).ruleSelector | default dict).matchLabels | default dict -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $labels -}}
{{- end }}

{{/*
The address the core reads Alertmanager at: the one set, or the one found.
*/}}
{{- define "themis.alertmanagerAddress" -}}
{{- $am := include "themis.alertmanagerValues" . | fromJson -}}
{{- $am.address | default (include "themis.alertmanagerFound" .) -}}
{{- end }}

{{/*
The Secrets the core reads Alertmanager with, projected into one volume:
its token, the password of its basic auth, its CA and a client
certificate, each when set. They go only with the address set with them.
*/}}
{{- define "themis.alertmanagerSecrets" -}}
{{- $am := include "themis.alertmanagerValues" . | fromJson -}}
{{- $basic := $am.basicAuth | default dict -}}
{{- $tls := $am.tls | default dict -}}
{{- if include "themis.alertmanagerEnabled" . }}
{{- if and (or $am.tokenSecret $basic.passwordSecret $tls.caSecret $tls.clientCertSecret $tls.insecureSkipVerify) (not $am.address) }}
{{- fail "alerting.alertmanager.address is required with its token, basic auth or TLS settings. Themis sends them only to the address set with them." }}
{{- end }}
{{- if and $am.tokenSecret $basic.passwordSecret }}
{{- fail "Set alerting.alertmanager.tokenSecret or alerting.alertmanager.basicAuth, not both." }}
{{- end }}
{{- with $am.tokenSecret }}
- secret: {name: {{ . }}, items: [{key: token, path: token}]}
{{- end }}
{{- with $basic.passwordSecret }}
- secret: {name: {{ . }}, items: [{key: password, path: password}]}
{{- end }}
{{- with $tls.caSecret }}
- secret: {name: {{ . }}, items: [{key: ca.crt, path: ca.crt}]}
{{- end }}
{{- with $tls.clientCertSecret }}
- secret: {name: {{ . }}, items: [{key: tls.crt, path: tls.crt}, {key: tls.key, path: tls.key}]}
{{- end }}
{{- end }}
{{- end }}

{{/*
The Secrets the core reads Prometheus with, projected into one volume: its
token, its CA and a client certificate, each when set. Empty without any, or
without an address.
*/}}
{{- define "themis.prometheusSecrets" -}}
{{- $prom := (.Values.metrics | default dict).prometheus | default dict -}}
{{- $tls := $prom.tls | default dict -}}
{{- if $prom.address }}
{{- with $prom.tokenSecret }}
- secret: {name: {{ . }}, items: [{key: token, path: token}]}
{{- end }}
{{- with $tls.caSecret }}
- secret: {name: {{ . }}, items: [{key: ca.crt, path: ca.crt}]}
{{- end }}
{{- with $tls.clientCertSecret }}
- secret: {name: {{ . }}, items: [{key: tls.crt, path: tls.crt}, {key: tls.key, path: tls.key}]}
{{- end }}
{{- end }}
{{- end }}

{{/*
The Secrets Themis makes for itself at first start, in its own namespace, as
`themis-core secrets` flags, each when the install doesn't provide it: the
tokens, the initial admin password and the bundled database's. The chart
renders no random values: Argo CD and Flux would make new ones at every
render.
*/}}
{{- define "themis.ownSecrets" -}}
{{- if not (.Values.tokens | default dict).existingSecret }}
- --tokens={{ include "themis.tokensSecret" . }}
{{- end }}
{{- if include "themis.ownInitialAdmin" . }}
- --initial-admin={{ include "themis.initialAdminSecret" . }}
{{- end }}
{{- if include "themis.ownDatabase" . }}
- --database={{ include "themis.databaseSecret" . }}
- --database-host={{ .Release.Name }}-postgres
{{- end }}
{{- end }}

{{- define "themis.ownInitialAdmin" -}}
{{- if and (not (include "themis.adminAccount" .)) (not (.Values.initialAdmin | default dict).existingSecret) }}true{{ end -}}
{{- end }}

{{- define "themis.ownDatabase" -}}
{{- if and .Values.postgres.enabled (not .Values.database.existingSecret) }}true{{ end -}}
{{- end }}


{{/*
A Secret an earlier chart made with Helm, rendered as it is, so helm upgrade
keeps it instead of deleting it, and keeps it on uninstall too, as the
database's volume is kept. Nothing under Argo CD or Flux, where lookup finds
nothing, nor for a Secret Themis made: Helm doesn't own those.
*/}}
{{- define "themis.keptSecret" -}}
{{- $s := lookup "v1" "Secret" .namespace .name -}}
{{- if and $s (eq (dig "metadata" "annotations" "meta.helm.sh/release-name" "" $s) .root.Release.Name) }}
---
apiVersion: v1
kind: Secret
metadata:
  name: {{ .name }}
  namespace: {{ .namespace }}
  labels: {{- include "themis.labels" .root | nindent 4 }}
  annotations:
    helm.sh/resource-policy: keep
type: Opaque
data: {{- toYaml $s.data | nindent 2 }}
{{- end }}
{{- end }}

{{/*
The alerts Themis answers, as an Alertmanager regular expression: those the
shipped rules name, which the scenario packs answer, and those of the
profiles in these values.
*/}}
{{- define "themis.alertNames" -}}
{{- $names := list -}}
{{- range ((.Files.Get "files/alert-rules.yaml" | fromYaml).groups | default list) -}}
{{- range .rules }}{{ $names = append $names .alert }}{{ end -}}
{{- end -}}
{{- range .Values.profiles -}}
{{- range ((.match | default dict).alertNames | default list) }}{{ $names = append $names . }}{{ end -}}
{{- end -}}
{{- $quoted := list -}}
{{- range ($names | uniq | sortAlpha) }}{{ $quoted = append $quoted (regexQuoteMeta .) }}{{ end -}}
{{- join "|" $quoted -}}
{{- end }}

{{/*
Whether the chart makes the AlertmanagerConfigs: asked for, and the cluster
serves them.
*/}}
{{- define "themis.alertmanagerConfigs" -}}
{{- $amc := (((.Values.alerting | default dict).webhook | default dict).alertmanagerConfig | default dict) -}}
{{- if and $amc.enabled (.Capabilities.APIVersions.Has "monitoring.coreos.com/v1alpha1/AlertmanagerConfig") }}true{{ end -}}
{{- end }}

{{/*
The Secret holding Themis's tokens and settings key: the one Themis
makes, or one the install provides.
*/}}
{{- define "themis.tokensSecret" -}}
{{- (.Values.tokens | default dict).existingSecret | default (printf "%s-tokens" .Release.Name) -}}
{{- end }}

{{/*
The username of the admin account the install configures, or nothing. A
password in values is refused: Git and Helm's release history keep values.
*/}}
{{- define "themis.adminAccount" -}}
{{- $initial := .Values.initialAdmin | default dict -}}
{{- $account := $initial.account | default dict -}}
{{- range $key := list "password" "passwordHash" }}
{{- if or (hasKey $initial $key) (hasKey $account $key) }}
{{- fail "Refused. initialAdmin holds a password. Values are kept in Git and in Helm's release history. Put the password or its hash in a Secret, and set initialAdmin.account.existingSecret." }}
{{- end }}
{{- end }}
{{- with $account.username }}
{{- $_ := required "initialAdmin.account.existingSecret is required with initialAdmin.account.username. Name the Secret that holds the password or its hash." $account.existingSecret }}
{{- . }}
{{- end }}
{{- end }}

{{/*
The Secret holding the initial admin password: the one Themis makes,
or one the install provides.
*/}}
{{- define "themis.initialAdminSecret" -}}
{{- (.Values.initialAdmin | default dict).existingSecret | default (printf "%s-initial-admin" .Release.Name) -}}
{{- end }}
