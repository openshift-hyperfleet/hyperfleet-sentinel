{{/*
Expand the name of the chart.
*/}}
{{- define "sentinel.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "sentinel.fullname" -}}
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
{{- define "sentinel.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "sentinel.labels" -}}
helm.sh/chart: {{ include "sentinel.chart" . }}
{{ include "sentinel.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- with .Values.labels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "sentinel.selectorLabels" -}}
app.kubernetes.io/name: {{ include "sentinel.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "sentinel.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "sentinel.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Validate required values that must not remain as placeholders.
*/}}
{{- define "sentinel.validateValues" -}}
{{- $effectiveRegistry := trim (toString (((.Values.global).imageRegistry) | default .Values.image.registry)) -}}
{{- if or (not $effectiveRegistry) (eq $effectiveRegistry "CHANGE_ME") -}}
{{- fail "image.registry must be set (e.g. --set image.registry=quay.io)" -}}
{{- end -}}
{{- $repository := trim (toString .Values.image.repository) -}}
{{- if or (not $repository) (eq $repository "CHANGE_ME") -}}
{{- fail "image.repository must be set (e.g. --set image.repository=openshift-hyperfleet/hyperfleet-sentinel)" -}}
{{- end -}}
{{- if not (trim (toString .Values.image.tag)) -}}
{{- fail "image.tag must be set (e.g. --set image.tag=abc1234)" -}}
{{- end -}}
{{- if .Values.config.clients.hyperfleetApi.auth.enabled -}}
{{- $tokenPath := trim (toString .Values.config.clients.hyperfleetApi.auth.tokenPath) -}}
{{- if not (hasPrefix "/" $tokenPath) -}}
{{- fail "config.clients.hyperfleetApi.auth.tokenPath must be an absolute path (e.g. /var/run/secrets/hyperfleet/token)" -}}
{{- end -}}
{{- if include "sentinel.postgresCAEnabled" . -}}
{{- $tokenDir := dir $tokenPath -}}
{{- $caDir := "/etc/hyperfleet/db-ca" -}}
{{- if or (eq $tokenDir $caDir) (hasPrefix (printf "%s/" $caDir) $tokenDir) (hasPrefix (printf "%s/" (trimSuffix "/" $tokenDir)) $caDir) -}}
{{- fail "config.clients.hyperfleetApi.auth.tokenPath must not be in, under or above /etc/hyperfleet/db-ca" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if eq .Values.broker.type "postgres" -}}
{{- if not (trim (toString .Values.broker.postgres.secretName)) -}}
{{- fail "broker.postgres.secretName must be set when broker.type is postgres" -}}
{{- end -}}
{{- if not (trim (toString .Values.broker.postgres.migrationSecretName)) -}}
{{- fail "broker.postgres.migrationSecretName must be set when broker.type is postgres" -}}
{{- end -}}
{{- if eq .Values.broker.postgres.secretName .Values.broker.postgres.migrationSecretName -}}
{{- fail "broker.postgres.secretName and broker.postgres.migrationSecretName must name different Secrets" -}}
{{- end -}}
{{- if and (eq .Values.broker.postgres.sslmode "disable") (not .Values.broker.postgres.devOptDown) -}}
{{- fail "broker.postgres.sslmode=disable requires broker.postgres.devOptDown=true (ADR-0033 dev opt-down, never in production)" -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Non-empty when the PostgreSQL connection verifies the server certificate and needs the CA bundle.
*/}}
{{- define "sentinel.postgresCAEnabled" -}}
{{- if and (eq .Values.broker.type "postgres") (eq .Values.broker.postgres.sslmode "verify-full") -}}
true
{{- end -}}
{{- end }}

{{/*
PostgreSQL env vars: the connection settings from the connection Secret, and the
user and password from credentialSecret.
*/}}
{{- define "sentinel.postgresEnv" -}}
- name: BROKER_POSTGRES_HOST
  valueFrom:
    secretKeyRef:
      name: {{ .root.Values.broker.postgres.secretName | quote }}
      key: db.host
- name: BROKER_POSTGRES_PORT
  valueFrom:
    secretKeyRef:
      name: {{ .root.Values.broker.postgres.secretName | quote }}
      key: db.port
- name: BROKER_POSTGRES_DATABASE
  valueFrom:
    secretKeyRef:
      name: {{ .root.Values.broker.postgres.secretName | quote }}
      key: db.name
- name: BROKER_POSTGRES_USER
  valueFrom:
    secretKeyRef:
      name: {{ .credentialSecret | quote }}
      key: db.user
- name: BROKER_POSTGRES_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ .credentialSecret | quote }}
      key: db.password
{{- end }}

{{/*
Container image reference.
*/}}
{{- define "sentinel.image" -}}
{{ ((.Values.global).imageRegistry) | default .Values.image.registry }}/{{ .Values.image.repository }}:{{ ((.Values.global).imageTag) | default .Values.image.tag }}
{{- end }}

{{/*
Create the name of the secret to use
*/}}
{{- define "sentinel.secretName" -}}
{{- if .Values.existingSecret }}
{{- .Values.existingSecret }}
{{- else }}
{{- include "sentinel.fullname" . }}-broker-credentials
{{- end }}
{{- end }}
