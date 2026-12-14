{{/*
Expand the plugin name.
*/}}
{{- define "dpu-host-reboot-console-plugin.name" -}}
{{- default .Chart.Name .Values.plugin.name | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "dpu-host-reboot-console-plugin.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "dpu-host-reboot-console-plugin.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "dpu-host-reboot-console-plugin.selectorLabels" -}}
app: {{ include "dpu-host-reboot-console-plugin.name" . }}
app.kubernetes.io/name: {{ include "dpu-host-reboot-console-plugin.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: {{ include "dpu-host-reboot-console-plugin.name" . }}
{{- end }}

{{/*
Certificate secret served by the OpenShift service CA.
*/}}
{{- define "dpu-host-reboot-console-plugin.certificateSecret" -}}
{{- default (printf "%s-cert" (include "dpu-host-reboot-console-plugin.name" .)) .Values.plugin.certificateSecretName }}
{{- end }}

{{/*
Plugin image. There is no default: the image is built from
console-plugin/Dockerfile, not shipped with the operator.
*/}}
{{- define "dpu-host-reboot-console-plugin.image" -}}
{{- $repository := required "plugin.image.repository is required: build and push console-plugin/Dockerfile, then pass --set plugin.image.repository=<repo> (see console-plugin/README.md)" .Values.plugin.image.repository }}
{{- $tag := required "plugin.image.tag is required: pass --set plugin.image.tag=<tag> for the plugin image you pushed (see console-plugin/README.md)" .Values.plugin.image.tag }}
{{- printf "%s:%s" $repository $tag }}
{{- end }}

{{/*
Service account name.
*/}}
{{- define "dpu-host-reboot-console-plugin.serviceAccountName" -}}
{{- include "dpu-host-reboot-console-plugin.name" . }}
{{- end }}

{{/*
Console operator patcher name.
*/}}
{{- define "dpu-host-reboot-console-plugin.patcherName" -}}
{{- printf "%s-patcher" (include "dpu-host-reboot-console-plugin.name" .) }}
{{- end }}

{{/*
Console operator patcher service account name.
*/}}
{{- define "dpu-host-reboot-console-plugin.patcherServiceAccountName" -}}
{{- include "dpu-host-reboot-console-plugin.patcherName" . }}
{{- end }}
