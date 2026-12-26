{{/*
Expand the name of the chart.
*/}}
{{- define "dpf-hcp-provisioner-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
Simplified to use just release name to avoid long concatenated names.
*/}}
{{- define "dpf-hcp-provisioner-operator.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "dpf-hcp-provisioner-operator.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "dpf-hcp-provisioner-operator.labels" -}}
helm.sh/chart: {{ include "dpf-hcp-provisioner-operator.chart" . }}
{{ include "dpf-hcp-provisioner-operator.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: dpf-hcp-provisioner-operator
{{- with .Values.commonLabels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "dpf-hcp-provisioner-operator.selectorLabels" -}}
app.kubernetes.io/name: {{ include "dpf-hcp-provisioner-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
control-plane: controller-manager
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "dpf-hcp-provisioner-operator.serviceAccountName" -}}
{{- default .Values.serviceAccount.name (include "dpf-hcp-provisioner-operator.fullname" .) }}
{{- end }}

{{/*
Namespace
*/}}
{{- define "dpf-hcp-provisioner-operator.namespace" -}}
{{- .Values.namespace | default "dpf-hcp-provisioner-system" }}
{{- end }}

{{/*
Image
*/}}
{{- define "dpf-hcp-provisioner-operator.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- $tag := .Values.image.tag | default .Chart.AppVersion }}
{{- printf "%s:%s" .Values.image.repository $tag }}
{{- end }}
{{- end }}

{{/* Schedule the manager and the upgrade hook on the same pool. */}}
{{- define "dpf-hcp-provisioner-operator.placement" -}}
{{- if eq .Values.placement.target "master" }}
nodeSelector:
  "node-role.kubernetes.io/master": ""
tolerations:
  - key: "node-role.kubernetes.io/master"
    operator: "Exists"
    effect: "NoSchedule"
{{- else if eq .Values.placement.target "worker" }}
nodeSelector:
  "node-role.kubernetes.io/worker": ""
{{- else if eq .Values.placement.target "custom" }}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}
{{- end }}
