{{/*
Chart name, truncated to the 63-character DNS label limit.
*/}}
{{- define "webshare-download-queue.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Release-scoped name used as the prefix of every resource.
*/}}
{{- define "webshare-download-queue.fullname" -}}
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

{{- define "webshare-download-queue.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "webshare-download-queue.labels" -}}
helm.sh/chart: {{ include "webshare-download-queue.chart" . }}
{{ include "webshare-download-queue.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "webshare-download-queue.selectorLabels" -}}
app.kubernetes.io/name: {{ include "webshare-download-queue.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "webshare-download-queue.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | toString) }}
{{- end }}

{{/*
Traefik rule shared by the HTTP and HTTPS routes.
*/}}
{{- define "webshare-download-queue.routeMatch" -}}
{{- $match := printf "Host(`%s`)" (required "ingress.hostname is required" .Values.ingress.hostname) }}
{{- $pathPrefix := .Values.ingress.pathPrefix }}
{{- if $pathPrefix }}
{{- $match = printf "%s && PathPrefix(`%s`)" $match $pathPrefix }}
{{- end }}
{{- $match }}
{{- end }}

{{- define "webshare-download-queue.tlsSecretName" -}}
{{- .Values.ingress.tls.secretName | default (printf "%s-tls" (include "webshare-download-queue.fullname" .)) }}
{{- end }}

{{- define "webshare-download-queue.webEndpointUrl" -}}
{{- .Values.webEndpoint.url | default (printf "https://%s%s" (required "ingress.hostname is required" .Values.ingress.hostname) .Values.ingress.pathPrefix) }}
{{- end }}

{{- define "webshare-download-queue.webEndpointIcon" -}}
{{- .Values.webEndpoint.icon | default (printf "%s/icon.svg" (include "webshare-download-queue.webEndpointUrl" . | trimSuffix "/")) }}
{{- end }}

{{- define "webshare-download-queue.stagingName" -}}
{{- printf "%s-staging" (include "webshare-download-queue.fullname" . | trunc 55 | trimSuffix "-") }}
{{- end }}

{{- define "webshare-download-queue.postgresqlHost" -}}
{{- printf "%s-postgresql" (include "webshare-download-queue.fullname" . | trunc 52 | trimSuffix "-") }}
{{- end }}

{{/*
Connection URL. Kubernetes expands $(POSTGRES_PASSWORD) from the env var declared before it.
*/}}
{{- define "webshare-download-queue.databaseUrl" -}}
{{- $url := printf "postgres://%s:$(POSTGRES_PASSWORD)@%s:5432/%s" .Values.postgresql.auth.username (include "webshare-download-queue.postgresqlHost" .) .Values.postgresql.auth.database }}
{{- with .Values.postgresql.databaseUrlParams }}
{{- $url = printf "%s?%s" $url . }}
{{- end }}
{{- $url }}
{{- end }}

{{/*
envFrom/env block shared by the app container, its init containers and any CronJob.
*/}}
{{- define "webshare-download-queue.containerEnv" -}}
{{- $fullname := include "webshare-download-queue.fullname" . }}
{{- $postgres := .Values.postgresql.enabled }}
{{- if or .Values.env $postgres }}
envFrom:
  - configMapRef:
      name: {{ $fullname }}
{{- end }}
{{- if or .Values.secretEnv $postgres }}
env:
  {{- range $key, $_ := .Values.secretEnv }}
  - name: {{ $key }}
    valueFrom:
      secretKeyRef:
        name: {{ $fullname }}
        key: {{ $key }}
  {{- end }}
  {{- if $postgres }}
  - name: POSTGRES_PASSWORD
    valueFrom:
      secretKeyRef:
        name: {{ $fullname }}
        key: postgres-password
  {{- with .Values.postgresql.databaseUrlEnv }}
  - name: {{ . }}
    value: {{ include "webshare-download-queue.databaseUrl" $ | quote }}
  {{- end }}
  {{- end }}
{{- end }}
{{- end }}
