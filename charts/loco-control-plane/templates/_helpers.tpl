{{- define "loco-control-plane.apiURL" -}}
{{- printf "http://%s-api.%s.svc" .Release.Name .Release.Namespace -}}
{{- end -}}

{{- define "loco-control-plane.gatewayRef" -}}
- name: {{ .Values.gateway.name }}
  namespace: {{ .Values.gatewayNamespace }}
{{- end -}}

{{- define "loco-control-plane.ingestRouted" -}}
{{- if and .Values.obsProxy.enabled .Values.obsProxy.ingest.hostname -}}
true
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.listeners" -}}
{{- $listeners := list -}}
{{- if .Values.ui.enabled -}}
{{- $listeners = append $listeners (dict "name" "ui" "hostname" .Values.ui.hostname) -}}
{{- end -}}
{{- if or (not .Values.ui.enabled) (ne .Values.ui.hostname .Values.controlPlaneHostname) -}}
{{- $listeners = append $listeners (dict "name" "api" "hostname" .Values.controlPlaneHostname) -}}
{{- end -}}
{{- if include "loco-control-plane.ingestRouted" . -}}
{{- $listeners = append $listeners (dict "name" "ingest" "hostname" .Values.obsProxy.ingest.hostname) -}}
{{- end -}}
{{- $extra := .Values.gateway.extraListeners -}}
{{- if .Values.registry.enabled -}}
{{- $extra = append $extra (dict "hostname" (include "loco-control-plane.registryHostname" .)) -}}
{{- end -}}
{{- range $extra -}}
{{- $hostname := .hostname -}}
{{- range $listeners -}}
{{- if eq .hostname $hostname -}}
{{- fail (printf "gateway.extraListeners repeats the hostname %s" $hostname) -}}
{{- end -}}
{{- end -}}
{{- $listeners = append $listeners (dict "name" .hostname "hostname" .hostname "namespaces" .namespaces) -}}
{{- end -}}
{{- if include "loco-control-plane.servesTLS" . -}}
{{- range $listeners -}}
{{- $_ := set . "secret" ($.Values.gateway.tlsSecretName | default (printf "%s-%s-tls" $.Release.Name .name)) -}}
{{- end -}}
{{- end -}}
{{- toJson $listeners -}}
{{- end -}}

{{/* gateway.service, with the listeners' hostnames for external-dns when dns.enabled. */}}
{{- define "loco-control-plane.gatewayService" -}}
{{- $service := deepCopy .Values.gateway.service -}}
{{- if .Values.dns.enabled -}}
{{- $annotations := $service.annotations | default dict -}}
{{- if hasKey $annotations "external-dns.kubernetes.io/hostname" -}}
{{- fail "gateway.service.annotations sets external-dns.kubernetes.io/hostname, which dns.enabled fills from the chart's hostnames" -}}
{{- end -}}
{{- $hostnames := list -}}
{{- range include "loco-control-plane.listeners" . | fromJsonArray -}}
{{- $hostnames = append $hostnames .hostname -}}
{{- end -}}
{{- $_ := set $annotations "external-dns.kubernetes.io/hostname" (join "," $hostnames) -}}
{{- $_ := set $service "annotations" $annotations -}}
{{- end -}}
{{- toYaml $service -}}
{{- end -}}

{{- define "loco-control-plane.issueCertificate" -}}
{{- $certManagerTLS := and .Values.certManager.enabled (not .Values.gateway.tlsSecretName) -}}
{{- if and $certManagerTLS .Values.gateway.create -}}
true
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.servesTLS" -}}
{{- if or .Values.gateway.tlsSecretName .Values.certManager.enabled -}}
true
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.clickhouseURL" -}}
{{- $root := .root -}}
{{- if $root.Values.clickhouse.enabled -}}
{{- $user := dict -}}
{{- range $root.Values.clickhouse.clickhouse.users -}}
{{- if hasPrefix $.grant (first .grants) -}}
{{- $user = . -}}
{{- end -}}
{{- end -}}
name: {{ required (printf "no ClickHouse user is granted %s" .grant) $user.password_secret_name | quote }}
key: url
{{- else -}}
name: {{ required (printf "%s.name is required" .path) .secret.name | quote }}
key: {{ required (printf "%s.key is required" .path) .secret.key | quote }}
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.openbaoName" -}}
{{- printf "%s-openbao" .Release.Name -}}
{{- end -}}

{{- define "loco-control-plane.openbaoPeers" -}}
{{- printf "%s-peers.%s.svc" (include "loco-control-plane.openbaoName" .) .Release.Namespace -}}
{{- end -}}

{{- define "loco-control-plane.openbaoNodeURL" -}}
{{- printf "https://%s-%d.%s:%v" (include "loco-control-plane.openbaoName" .root) (int .index) (include "loco-control-plane.openbaoPeers" .root) .root.Values.openbao.port -}}
{{- end -}}

{{- define "loco-control-plane.openbaoURL" -}}
{{- if .Values.openbao.enabled -}}
{{- printf "https://%s.%s.svc:%v" (include "loco-control-plane.openbaoName" .) .Release.Namespace .Values.openbao.port -}}
{{- else -}}
{{- required "openbao.external.address is required when openbao.enabled is false" .Values.openbao.external.address -}}
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.openbaoTLSSecret" -}}
{{- printf "%s-tls" (include "loco-control-plane.openbaoName" .) -}}
{{- end -}}

{{- define "loco-control-plane.openbaoCAFile" -}}
/var/run/secrets/openbao-ca/ca.crt
{{- end -}}

{{- define "loco-control-plane.openbaoCAVolume" -}}
- name: openbao-ca
  secret:
    secretName: {{ include "loco-control-plane.openbaoTLSSecret" . }}
    items:
      - key: ca.crt
        path: ca.crt
{{- end -}}

{{- define "loco-control-plane.openbaoSetupName" -}}
{{- printf "%s-setup" (include "loco-control-plane.openbaoName" .) -}}
{{- end -}}

{{- define "loco-control-plane.openbaoSnapshotName" -}}
{{- printf "%s-snapshot" (include "loco-control-plane.openbaoName" .) -}}
{{- end -}}

{{- define "loco-control-plane.openbaoInitSecret" -}}
{{- printf "%s-init" (include "loco-control-plane.openbaoName" .) -}}
{{- end -}}

{{- define "loco-control-plane.openbaoInitSecretEnv" -}}
- name: INIT_SECRET
  value: {{ include "loco-control-plane.openbaoInitSecret" . }}
- name: NAMESPACE
  value: {{ .Release.Namespace }}
- name: INIT_SECRET_PATCH
  value: /work/init-secret.json
{{- end -}}

{{- define "loco-control-plane.apiServiceAccount" -}}
{{- printf "%s-api" .Release.Name -}}
{{- end -}}

{{/* Fails when the cluster lacks the Secret; rendering without a cluster passes. namespace defaults to the release's. */}}
{{- define "loco-control-plane.requireSecret" -}}
{{- $name := required (printf "%s is required" .path) .name -}}
{{- $namespace := .namespace | default .root.Release.Namespace -}}
{{- if lookup "v1" "Namespace" "" .root.Release.Namespace -}}
{{- if not (lookup "v1" "Secret" $namespace $name) -}}
{{- fail (printf "%s names Secret %s, which does not exist in namespace %s" .path $name $namespace) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.openbaoConfig" -}}
{{- $seal := .Values.openbao.seal -}}
ui = false
disable_mlock = true

listener "tcp" {
  address         = "0.0.0.0:{{ .Values.openbao.port }}"
  cluster_address = "0.0.0.0:{{ .Values.openbao.clusterPort }}"
  tls_cert_file   = "/openbao/tls/tls.crt"
  tls_key_file    = "/openbao/tls/tls.key"
}

storage "raft" {
  path = "/openbao/file"
{{- range $index := until (int .Values.openbao.replicas) }}
  retry_join {
    leader_api_addr     = "{{ include "loco-control-plane.openbaoNodeURL" (dict "root" $ "index" $index) }}"
    leader_ca_cert_file = "/openbao/tls/ca.crt"
  }
{{- end }}
}
{{ if eq $seal.type "static" }}
seal "static" {
  current_key_id = {{ required "openbao.seal.static.keyId is required" $seal.static.keyId | quote }}
  current_key    = "file:///openbao/seal/key"
}
{{- else if eq $seal.type "awskms" }}
seal "awskms" {
  region     = {{ required "openbao.seal.awskms.region is required" $seal.awskms.region | quote }}
  kms_key_id = {{ required "openbao.seal.awskms.kmsKeyId is required" $seal.awskms.kmsKeyId | quote }}
{{- with $seal.awskms.endpoint }}
  endpoint   = {{ . | quote }}
{{- end }}
}
{{- else if eq $seal.type "transit" }}
seal "transit" {
  address    = {{ required "openbao.seal.transit.address is required" $seal.transit.address | quote }}
  mount_path = {{ required "openbao.seal.transit.mount is required" $seal.transit.mount | quote }}
  key_name   = {{ required "openbao.seal.transit.key is required" $seal.transit.key | quote }}
}
{{- end }}
{{- end -}}

{{- define "loco-control-plane.restrictedContainer" -}}
allowPrivilegeEscalation: false
capabilities:
  drop:
    - ALL
{{- end -}}

{{- define "loco-control-plane.openbaoSetupEnv" -}}
- name: BAO_ADDR
  value: {{ include "loco-control-plane.openbaoNodeURL" (dict "root" . "index" 0) | quote }}
- name: BAO_CACERT
  value: {{ include "loco-control-plane.openbaoCAFile" . }}
- name: OPENBAO_INIT_FILE
  value: /work/init.json
{{- end -}}

{{- define "loco-control-plane.openbaoSetupMounts" -}}
- name: work
  mountPath: /work
- name: scripts
  mountPath: /scripts
  readOnly: true
- name: openbao-ca
  mountPath: /var/run/secrets/openbao-ca
  readOnly: true
{{- end -}}

{{- define "loco-control-plane.apiSettings" -}}
{{- $settings := dict }}
{{- range $key, $env := dict "orgsPerUser" "LOCO_LIMIT_ORGS_PER_USER" "workspacesPerOrg" "LOCO_LIMIT_WORKSPACES_PER_ORG" "membersPerOrg" "LOCO_LIMIT_MEMBERS_PER_ORG" "invitationsPerOrg" "LOCO_LIMIT_INVITATIONS_PER_ORG" "environmentsPerWorkspace" "LOCO_LIMIT_ENVIRONMENTS_PER_WORKSPACE" "resourcesPerWorkspace" "LOCO_LIMIT_RESOURCES_PER_WORKSPACE" "webhooksPerWorkspace" "LOCO_LIMIT_WEBHOOKS_PER_WORKSPACE" "tokensPerEntity" "LOCO_LIMIT_TOKENS_PER_ENTITY" "secretsPerEnvironment" "LOCO_LIMIT_SECRETS_PER_ENVIRONMENT" "deploymentHistory" "LOCO_LIMIT_DEPLOYMENT_HISTORY" "buildHistory" "LOCO_LIMIT_BUILD_HISTORY" "logRetentionDays" "LOCO_LIMIT_LOG_RETENTION_DAYS" "traceRetentionDays" "LOCO_LIMIT_TRACE_RETENTION_DAYS" "metricRetentionDays" "LOCO_LIMIT_METRIC_RETENTION_DAYS" "expiredTokenRetentionDays" "LOCO_LIMIT_EXPIRED_TOKEN_RETENTION_DAYS" "servicesPerFile" "LOCO_LIMIT_SERVICES_PER_FILE" "jobRunHistory" "LOCO_LIMIT_JOB_RUN_HISTORY" }}
{{- $value := index $.Values.api.limits $key }}
{{- if and (ne (toString $value) "<nil>") (ne (toString $value) "") }}
{{- $_ := set $settings $env $value }}
{{- end }}
{{- end }}
{{- range $key, $env := dict "cpu" "LOCO_DEFAULT_CPU" "memory" "LOCO_DEFAULT_MEMORY" "disk" "LOCO_DEFAULT_DISK" "minReplicas" "LOCO_DEFAULT_MIN_REPLICAS" "maxReplicas" "LOCO_DEFAULT_MAX_REPLICAS" "cpuTarget" "LOCO_DEFAULT_CPU_TARGET" "pathPrefix" "LOCO_DEFAULT_PATH_PREFIX" "idleTimeout" "LOCO_DEFAULT_IDLE_TIMEOUT" "healthPath" "LOCO_DEFAULT_HEALTH_PATH" "healthInterval" "LOCO_DEFAULT_HEALTH_INTERVAL" "healthTimeout" "LOCO_DEFAULT_HEALTH_TIMEOUT" "healthFailThreshold" "LOCO_DEFAULT_HEALTH_FAIL_THRESHOLD" "healthStartupGracePeriod" "LOCO_DEFAULT_HEALTH_STARTUP_GRACE_PERIOD" "maxRestarts" "LOCO_DEFAULT_MAX_RESTARTS" "deployTimeout" "LOCO_DEFAULT_DEPLOY_TIMEOUT" "jobTimeout" "LOCO_DEFAULT_JOB_TIMEOUT" "jobMinInterval" "LOCO_JOB_MIN_INTERVAL" }}
{{- $value := index $.Values.api.defaults $key }}
{{- if and (ne (toString $value) "<nil>") (ne (toString $value) "") }}
{{- $_ := set $settings $env $value }}
{{- end }}
{{- end }}
{{- range $key, $env := dict "events" "EVENTS_RETENTION" "audit" "AUDIT_RETENTION" "images" "LOCO_IMAGE_RETENTION" }}
{{- $value := index $.Values.api.retention $key }}
{{- if and (ne (toString $value) "<nil>") (ne (toString $value) "") }}
{{- $_ := set $settings $env $value }}
{{- end }}
{{- end }}
{{- range $key, $env := dict "pendingFor" "LOCO_ALERT_PENDING_FOR" "collectorQueuePercent" "LOCO_ALERT_COLLECTOR_QUEUE_PERCENT" "podLimitPercent" "LOCO_ALERT_POD_LIMIT_PERCENT" "agentReconnects" "LOCO_ALERT_AGENT_RECONNECTS" "clickhouseDiskPercent" "LOCO_ALERT_CLICKHOUSE_DISK_PERCENT" "objectStorePercent" "LOCO_ALERT_OBJECT_STORE_PERCENT" "postgresConnectionsPercent" "LOCO_ALERT_POSTGRES_CONNECTIONS_PERCENT" "volumePoolPercent" "LOCO_ALERT_VOLUME_POOL_PERCENT" }}
{{- $value := index $.Values.api.alerts $key }}
{{- if and (ne (toString $value) "<nil>") (ne (toString $value) "") }}
{{- $_ := set $settings $env $value }}
{{- end }}
{{- end }}
{{- range $key, $env := dict "ttl" "LOCO_CLUSTER_JOIN_TOKEN_TTL" "maxTtl" "LOCO_CLUSTER_JOIN_TOKEN_MAX_TTL" }}
{{- $value := index $.Values.api.joinToken $key }}
{{- if and (ne (toString $value) "<nil>") (ne (toString $value) "") }}
{{- $_ := set $settings $env $value }}
{{- end }}
{{- end }}
{{- with $.Values.api.github.appId }}
{{- $_ := set $settings "LOCO_GITHUB_APP_ID" (int64 . | toString) }}
{{- end }}
{{- range $key, $env := dict "appSlug" "LOCO_GITHUB_APP_SLUG" "clientId" "LOCO_GITHUB_CLIENT_ID" }}
{{- with index $.Values.api.github $key }}
{{- $_ := set $settings $env . }}
{{- end }}
{{- end }}
{{- $_ := set $settings "LOCO_MAX_STREAMS" $.Values.api.streams.maxPerReplica }}
{{- $_ := set $settings "LOCO_MAX_CALLER_STREAMS" $.Values.api.streams.maxPerCaller }}
{{- $_ := set $settings "LOCO_SYSTEM_RETENTION_DAYS" $.Values.platformTelemetry.retentionDays }}
{{- with $.Values.api.releaseVersion }}
{{- $_ := set $settings "LOCO_RELEASE_VERSION" . }}
{{- end }}
{{- with $.Values.defaultRegion }}
{{- $_ := set $settings "LOCO_DEFAULT_REGION" . }}
{{- end }}
{{- with $.Values.deploymentMode }}
{{- $_ := set $settings "LOCO_DEPLOYMENT_MODE" . }}
{{- end }}
{{- if $.Values.dns.enabled }}
{{- $_ := set $settings "LOCO_DNS_NAMESPACE" $.Release.Namespace }}
{{- if not $.Values.dns.domains }}
{{- fail "dns.domains is required when dns.enabled is true" }}
{{- end }}
{{- $_ := set $settings "LOCO_DNS_DOMAINS" (join "," $.Values.dns.domains) }}
{{- end }}
{{- if $.Values.registry.enabled }}
{{- $_ := set $settings "LOCO_REGISTRY_HOST" (include "loco-control-plane.registryHostname" $) }}
{{- $_ := set $settings "LOCO_REGISTRY_URL" (printf "%s://%s" (include "loco-control-plane.registryScheme" $) (include "loco-control-plane.registryHostname" $)) }}
{{- end }}
{{- if and $.Values.ui.enabled (not (hasKey $.Values.api.env "LOCO_SCHEMA_URL")) }}
{{- $_ := set $settings "LOCO_SCHEMA_URL" (printf "%s://%s/schemas/loco.v1.json" (include "loco-control-plane.registryScheme" $) $.Values.ui.hostname) }}
{{- end }}
{{- toYaml $settings }}
{{- end }}

{{- define "loco-control-plane.spreadByNode" -}}
- maxSkew: 1
  topologyKey: kubernetes.io/hostname
  whenUnsatisfiable: ScheduleAnyway
  labelSelector:
    matchLabels:
      {{- toYaml . | nindent 6 }}
{{- end -}}

{{- define "loco-control-plane.postgresCluster" -}}
{{- printf "%s-postgres" .Release.Name -}}
{{- end -}}

{{- define "loco-control-plane.registryHostname" -}}
{{- required "registry.hostname is required when registry.enabled is true" .Values.registry.hostname -}}
{{- end -}}

{{- define "loco-control-plane.registryScheme" -}}
{{- ternary "https" "http" (not (empty (include "loco-control-plane.servesTLS" .))) -}}
{{- end -}}

{{- define "loco-control-plane.registryService" -}}
{{- if .Values.api.registry.service -}}
{{- .Values.api.registry.service -}}
{{- else if .Values.registry.enabled -}}
{{- include "loco-control-plane.registryHostname" . -}}
{{- else -}}
{{- fail "api.registry.service is required when api.registry.auth is token" -}}
{{- end -}}
{{- end -}}

{{/* Non-empty when control-plane components send their own telemetry to the observability proxy's system ingest. */}}
{{- define "loco-control-plane.systemIngest" -}}
{{- if and .Values.platformTelemetry.enabled (not .Values.platformTelemetry.exporter.endpoint) -}}
{{- if not .Values.obsProxy.enabled -}}
{{- fail "platformTelemetry without exporter.endpoint requires obsProxy.enabled" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.systemIngestSecret" -}}
{{ .Release.Name }}-system-ingest-token
{{- end -}}

{{/* Variables platformTelemetry owns; user env entries must not override its identity or exporter. */}}
{{- define "loco-control-plane.otlpExporterEnv" -}}
{{- $names := list "OTEL_RESOURCE_ATTRIBUTES" "LOCO_TRUST_TRACE_PARENT" "LOCO_SYSTEM_INGEST_TOKEN" "LOCO_POD_UID" "LOCO_POD_NAME" -}}
{{- range $signal := list "" "TRACES_" "METRICS_" -}}
{{- range $setting := list "ENDPOINT" "HEADERS" -}}
{{- $names = append $names (printf "OTEL_EXPORTER_OTLP_%s%s" $signal $setting) -}}
{{- end -}}
{{- end -}}
{{- toYaml $names -}}
{{- end -}}

{{- define "loco-control-plane.platformTelemetryEnv" -}}
{{- $env := .env -}}
{{- $path := .path -}}
{{- with .root -}}
{{- if .Values.platformTelemetry.enabled }}
{{- range $name := include "loco-control-plane.otlpExporterEnv" . | fromYamlArray }}
{{- if hasKey $env $name }}
{{- fail (printf "%s is set in both %s and platformTelemetry" $name $path) }}
{{- end }}
{{- end }}
{{- if include "loco-control-plane.systemIngest" . }}
- name: LOCO_SYSTEM_INGEST_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ include "loco-control-plane.systemIngestSecret" . }}
      key: token
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ printf "http://%s-obs-proxy-ingest.%s.svc:%v" .Release.Name .Release.Namespace .Values.obsProxy.ingest.httpPort | quote }}
- name: OTEL_EXPORTER_OTLP_HEADERS
  value: "Authorization=Bearer%20$(LOCO_SYSTEM_INGEST_TOKEN)"
{{- else }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ .Values.platformTelemetry.exporter.endpoint | quote }}
{{- with .Values.platformTelemetry.exporter.headers }}
{{- $headers := list }}
{{- range $key, $value := . }}
{{- $headers = append $headers (printf "%s=%s" $key ($value | urlquery | replace "+" "%20")) }}
{{- end }}
- name: OTEL_EXPORTER_OTLP_HEADERS
  value: {{ join "," $headers | quote }}
{{- end }}
{{- end }}
- name: LOCO_POD_UID
  valueFrom:
    fieldRef:
      fieldPath: metadata.uid
- name: LOCO_POD_NAME
  valueFrom:
    fieldRef:
      fieldPath: metadata.name
- name: OTEL_RESOURCE_ATTRIBUTES
  value: {{ printf "service.instance.id=$(LOCO_POD_UID),loco.replica=$(LOCO_POD_NAME),loco.region=%s" (required "platformTelemetry.region is required when platform telemetry is enabled" .Values.platformTelemetry.region) | quote }}
{{- if include "loco-control-plane.gatewayTracing" . }}
- name: LOCO_TRUST_TRACE_PARENT
  value: "true"
{{- end }}
{{- end }}
{{- end -}}
{{- end -}}

{{/* Non-empty when the chart's gateway sends its traces to the cluster collector, which exports them to the system ingest. */}}
{{- define "loco-control-plane.gatewayTracing" -}}
{{- if and .Values.gateway.create (hasKey .Subcharts "clusterCollector") (include "loco-control-plane.systemIngest" .) -}}
true
{{- end -}}
{{- end -}}
