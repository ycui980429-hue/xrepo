# xrepo Helm 模板辅助函数
#
# 统一命名规则与标签，保证资源可被 Helm 正确管理与追踪。

{{/*
展开为资源名称：优先使用 fullnameOverride，其次 release-chart 组合。
*/}}
{{- define "xrepo.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
通用标签集合。
*/}}
{{- define "xrepo.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/name: {{ default .Chart.Name .Values.nameOverride }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/component: registry
{{- end -}}

{{/*
选择器标签：必须保持稳定，不可包含版本号。
*/}}
{{- define "xrepo.selectorLabels" -}}
app.kubernetes.io/name: {{ default .Chart.Name .Values.nameOverride }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
ServiceAccount 名称。
*/}}
{{- define "xrepo.serviceAccountName" -}}
{{- printf "%s" (include "xrepo.fullname" .) -}}
{{- end -}}
