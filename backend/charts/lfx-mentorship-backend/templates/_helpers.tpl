{{- /*
Copyright The Linux Foundation and each contributor to LFX.
SPDX-License-Identifier: MIT
*/ -}}
{{/*
Expand the name of the chart.
*/}}
{{- define "lfx-v2-mentorship-service.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "lfx-v2-mentorship-service.fullname" -}}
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
Create chart label.
*/}}
{{- define "lfx-v2-mentorship-service.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "lfx-v2-mentorship-service.labels" -}}
helm.sh/chart: {{ include "lfx-v2-mentorship-service.chart" . }}
{{ include "lfx-v2-mentorship-service.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "lfx-v2-mentorship-service.selectorLabels" -}}
app.kubernetes.io/name: {{ include "lfx-v2-mentorship-service.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
ServiceAccount name.
*/}}
{{- define "lfx-v2-mentorship-service.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "lfx-v2-mentorship-service.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Audit env for the program activity log (specs/002-program-activity-log/contracts/configuration.md).
Call with (dict "root" $ "dispatch" true) on the API, which runs the relay, and with
"dispatch" false on the jobs, which only capture.
*/}}
{{- define "lfx-v2-mentorship-service.auditEnv" -}}
{{- $audit := .root.Values.audit -}}
- name: AUDIT_CAPTURE_ENABLED
  value: {{ $audit.captureEnabled | quote }}
- name: AUDIT_WRITES_PAUSED
  value: {{ $audit.writesPaused | quote }}
- name: AUDIT_SERVICE_ACTOR
  value: {{ $audit.serviceActor | quote }}
- name: AUDIT_OUTBOX_RETENTION
  value: {{ $audit.outboxRetention | quote }}
{{- if .dispatch }}
- name: AUDIT_BACKFILL_DISPATCH_ENABLED
  value: {{ $audit.backfillDispatchEnabled | quote }}
- name: AUDIT_MUTATION_DISPATCH_ENABLED
  value: {{ $audit.mutationDispatchEnabled | quote }}
- name: AUDIT_RELAY_MAX_ATTEMPTS
  value: {{ $audit.relayMaxAttempts | quote }}
- name: AUDIT_RELAY_INTERVAL
  value: {{ $audit.relayInterval | quote }}
{{- if $audit.tokenSecretName }}
- name: AUDIT_TOKEN_FILE
  value: "/var/run/audit/authorization"
{{- end }}
{{- end }}
{{- end }}
