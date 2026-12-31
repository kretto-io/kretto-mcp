{{/*
Expand the name of the chart.
*/}}
{{- define "kretto-mcp.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "kretto-mcp.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "kretto-mcp.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "kretto-mcp.labels" -}}
helm.sh/chart: {{ include "kretto-mcp.chart" . }}
{{ include "kretto-mcp.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "kretto-mcp.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kretto-mcp.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "kretto-mcp.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "kretto-mcp.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Name of the ConfigMap rendered from envRenderConfigMap.
*/}}
{{- define "kretto-mcp.envConfigMapName" -}}
{{- printf "%s-env-config" (include "kretto-mcp.fullname" .) -}}
{{- end }}

{{/*
Full image path with global registry support
Usage: {{ include "kretto-mcp.image" (dict "root" . "image" .Values.image) }}
*/}}
{{- define "kretto-mcp.image" -}}
  {{- $registry := .root.Values.global.registry | default .image.registry | default "" -}}
  {{- $repository := .image.repository -}}
  {{- $tag := .image.tag | default .root.Chart.AppVersion -}}
  {{- $digest := .image.digest | default "" -}}
  {{- if $digest -}}
    {{- if $registry -}}
      {{- printf "%s/%s@%s" $registry $repository $digest -}}
    {{- else -}}
      {{- printf "%s@%s" $repository $digest -}}
    {{- end -}}
  {{- else if $registry -}}
    {{- printf "%s/%s:%s" $registry $repository $tag -}}
  {{- else -}}
    {{- printf "%s:%s" $repository $tag -}}
  {{- end -}}
{{- end }}

{{/*
Get imagePullSecrets with global fallback
Usage: {{ include "kretto-mcp.imagePullSecrets" . }}
*/}}
{{- define "kretto-mcp.imagePullSecrets" -}}
{{- $secrets := .Values.global.imagePullSecrets | default .Values.imagePullSecrets -}}
{{- if $secrets }}
imagePullSecrets:
  {{- toYaml $secrets | nindent 2 }}
{{- end }}
{{- end }}

{{/*
Check whether an explicit entry for the variable exists in .Values.env
Usage: {{ include "kretto-mcp.hasEnvVar" (dict "ctx" $ "varName" "TOOLS") }}
Returns: true/false
*/}}
{{- define "kretto-mcp.hasEnvVar" -}}
  {{- $hasVar := false -}}
  {{- $varName := .varName -}}
  {{- if .ctx.Values.env -}}
    {{- range .ctx.Values.env -}}
      {{- if eq .name $varName -}}
        {{- $hasVar = true -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
  {{- $hasVar -}}
{{- end }}

{{/*
Env entry with a literal value; skipped when .Values.env already defines the variable.
Usage: {{ include "kretto-mcp.envLiteral" (dict "ctx" . "name" "TOOLS" "value" .Values.tools) }}
*/}}
{{- define "kretto-mcp.envLiteral" -}}
{{- if eq (include "kretto-mcp.hasEnvVar" (dict "ctx" .ctx "varName" .name)) "false" -}}
- name: {{ .name }}
  value: {{ .value | toString | quote }}
{{- end -}}
{{- end }}

{{/*
Env entry from an existing Secret key; skipped when .Values.env already defines the variable.
Usage: {{ include "kretto-mcp.envSecretKeyRef" (dict "ctx" . "name" "KRETTO_TOKEN" "secret" "s" "key" "k") }}
*/}}
{{- define "kretto-mcp.envSecretKeyRef" -}}
{{- if eq (include "kretto-mcp.hasEnvVar" (dict "ctx" .ctx "varName" .name)) "false" -}}
- name: {{ .name }}
  valueFrom:
    secretKeyRef:
      name: {{ .secret | quote }}
      key: {{ .key | quote }}
{{- end -}}
{{- end }}

{{/*
GOMEMLIMIT = resources.limits.memory × goMemLimit.ratio; an explicit GOMEMLIMIT entry in env wins.
Usage: {{ include "kretto-mcp.goMemLimitEnv" . | nindent 12 }}
*/}}
{{- define "kretto-mcp.goMemLimitEnv" -}}
  {{- if .Values.goMemLimit.enabled -}}
    {{- $hasVar := include "kretto-mcp.hasEnvVar" (dict "ctx" . "varName" "GOMEMLIMIT") -}}
    {{- if eq $hasVar "false" -}}
      {{- $limits := (.Values.resources | default dict).limits | default dict -}}
      {{- $raw := required "goMemLimit.enabled requires resources.limits.memory" $limits.memory -}}
      {{- include "kretto-mcp.goMemLimitEntry" (dict "quantity" $raw "ratio" .Values.goMemLimit.ratio) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}

{{/*
GOMEMLIMIT bytes from a memory quantity and a ratio; fails on an unknown suffix or a bad ratio.
Usage: {{ include "kretto-mcp.goMemLimitEntry" (dict "quantity" "64Mi" "ratio" 0.9) }}
*/}}
{{- define "kretto-mcp.goMemLimitEntry" -}}
  {{- $raw := toString .quantity -}}
  {{- $units := dict "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "k" 1000.0 "K" 1000.0 "M" 1000000.0 "G" 1000000000.0 "T" 1000000000000.0 -}}
  {{- $number := $raw -}}
  {{- $multiplier := 1.0 -}}
  {{- range $suffix, $mult := $units -}}
    {{- if and (hasSuffix $suffix $raw) (gt (len $raw) (len $suffix)) -}}
      {{- $number = trimSuffix $suffix $raw -}}
      {{- $multiplier = $mult -}}
    {{- end -}}
  {{- end -}}
  {{- if not (regexMatch "^[0-9]+(\\.[0-9]+)?$" $number) -}}
    {{- fail (printf "resources.limits.memory=%q: unsupported quantity, use bytes or Ki/Mi/Gi/Ti/k/M/G/T" $raw) -}}
  {{- end -}}
  {{- $bytes := int64 (mulf (float64 $number) $multiplier (float64 .ratio)) -}}
- name: GOMEMLIMIT
  value: {{ printf "%d" $bytes | quote }}
{{- end }}

{{/*
Scheme of the health probes: HTTPS when the MCP endpoint serves TLS inside the pod.
*/}}
{{- define "kretto-mcp.probeScheme" -}}
{{- if .Values.http.tls.secretName }}HTTPS{{ else }}HTTP{{ end -}}
{{- end }}

{{/*
Validate the value combinations the application would refuse at start; contradictions fail the
render, a missing credential is reported by NOTES.txt and refused by the server itself. Structural
values (a required url, a non-empty exposure, the ratio range) are gated by values.schema.json.
*/}}
{{- define "kretto-mcp.validate" -}}
{{- if and .Values.metrics.enabled (eq (int .Values.metrics.port) (int .Values.service.port)) -}}
{{- fail "metrics.port must differ from service.port: /metrics is served by a separate listener" -}}
{{- end -}}
{{- if and .Values.http.forwardToken .Values.kretto.tokenSecretName -}}
{{- fail "http.forwardToken and kretto.tokenSecretName are mutually exclusive: with token forwarding the kretto token comes from the MCP HTTP request" -}}
{{- end -}}
{{- if and .Values.http.forwardToken .Values.http.auth.secretName -}}
{{- fail "http.forwardToken and http.auth.secretName are mutually exclusive: the gate token and the forwarded token would share the Authorization header" -}}
{{- end -}}
{{- if and .Values.http.toolProfiles (not .Values.http.forwardToken) -}}
{{- fail "http.toolProfiles requires http.forwardToken=true" -}}
{{- end -}}
{{- end }}
