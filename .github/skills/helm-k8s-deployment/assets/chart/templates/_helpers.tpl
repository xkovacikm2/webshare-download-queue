{{/*
Chart name, truncated to the 63-character DNS label limit.
*/}}
{{- define "__CHART__.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Release-scoped name used as the prefix of every resource.
*/}}
{{- define "__CHART__.fullname" -}}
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

{{- define "__CHART__.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "__CHART__.labels" -}}
helm.sh/chart: {{ include "__CHART__.chart" . }}
{{ include "__CHART__.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "__CHART__.selectorLabels" -}}
app.kubernetes.io/name: {{ include "__CHART__.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "__CHART__.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | toString) }}
{{- end }}

{{/*
Traefik rule shared by the HTTP and HTTPS routes.
*/}}
{{- define "__CHART__.routeMatch" -}}
{{- $match := printf "Host(`%s`)" (required "ingress.hostname is required" .Values.ingress.hostname) }}
#@if api
{{- $pathPrefix := required "ingress.pathPrefix is required for a backend API" .Values.ingress.pathPrefix }}
#@else
{{- $pathPrefix := .Values.ingress.pathPrefix }}
#@endif
{{- if $pathPrefix }}
{{- $match = printf "%s && PathPrefix(`%s`)" $match $pathPrefix }}
{{- end }}
{{- $match }}
{{- end }}

{{- define "__CHART__.tlsSecretName" -}}
{{- .Values.ingress.tls.secretName | default (printf "%s-tls" (include "__CHART__.fullname" .)) }}
{{- end }}
#@if !api

{{- define "__CHART__.webEndpointUrl" -}}
{{- .Values.webEndpoint.url | default (printf "https://%s%s" (required "ingress.hostname is required" .Values.ingress.hostname) .Values.ingress.pathPrefix) }}
{{- end }}

{{- define "__CHART__.webEndpointIcon" -}}
{{- .Values.webEndpoint.icon | default (printf "%s/icon.png" (include "__CHART__.webEndpointUrl" . | trimSuffix "/")) }}
{{- end }}
#@endif
#@if postgresql

{{- define "__CHART__.postgresqlHost" -}}
{{- printf "%s-postgresql" (include "__CHART__.fullname" . | trunc 52 | trimSuffix "-") }}
{{- end }}

{{/*
Connection URL. Kubernetes expands $(POSTGRES_PASSWORD) from the env var declared before it.
*/}}
{{- define "__CHART__.databaseUrl" -}}
{{- $url := printf "postgres://%s:$(POSTGRES_PASSWORD)@%s:5432/%s" .Values.postgresql.auth.username (include "__CHART__.postgresqlHost" .) .Values.postgresql.auth.database }}
{{- with .Values.postgresql.databaseUrlParams }}
{{- $url = printf "%s?%s" $url . }}
{{- end }}
{{- $url }}
{{- end }}
#@endif

{{/*
envFrom/env block shared by the app container, its init containers and any CronJob.
*/}}
{{- define "__CHART__.containerEnv" -}}
{{- $fullname := include "__CHART__.fullname" . }}
#@if postgresql
{{- $postgres := .Values.postgresql.enabled }}
{{- if or .Values.env $postgres }}
#@else
{{- if .Values.env }}
#@endif
envFrom:
  - configMapRef:
      name: {{ $fullname }}
{{- end }}
#@if postgresql
{{- if or .Values.secretEnv $postgres }}
#@else
{{- if .Values.secretEnv }}
#@endif
env:
  {{- range $key, $_ := .Values.secretEnv }}
  - name: {{ $key }}
    valueFrom:
      secretKeyRef:
        name: {{ $fullname }}
        key: {{ $key }}
  {{- end }}
#@if postgresql
  {{- if $postgres }}
  - name: POSTGRES_PASSWORD
    valueFrom:
      secretKeyRef:
        name: {{ $fullname }}
        key: postgres-password
  {{- with .Values.postgresql.databaseUrlEnv }}
  - name: {{ . }}
    value: {{ include "__CHART__.databaseUrl" $ | quote }}
  {{- end }}
  {{- end }}
#@endif
{{- end }}
{{- end }}
