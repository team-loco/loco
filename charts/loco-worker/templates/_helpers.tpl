{{- define "loco-worker.certificate" -}}
{{- printf "%s-%s" (index . 0).Release.Name (index . 1) -}}
{{- end -}}

{{- define "loco-worker.tlsSecret" -}}
{{- default (printf "%s-tls" (include "loco-worker.certificate" .)) (index . 0).Values.certManager.existingTLSSecret -}}
{{- end -}}

{{- define "loco-worker.certificates" -}}
{{- if not .Values.certManager.existingTLSSecret -}}
{{- $names := list -}}
{{- range .Values.global.domain.apps -}}
{{- $names = append $names (include "loco-worker.certificate" (list $ .)) -}}
{{- end -}}
{{- join "," $names -}}
{{- end -}}
{{- end -}}

{{- define "loco-worker.gateway" -}}
eg
{{- end -}}

{{/* Ports of the gateway's HTTP and HTTPS listeners. */}}
{{- define "loco-worker.gatewayHTTPPort" -}}80{{- end -}}
{{- define "loco-worker.gatewayHTTPSPort" -}}443{{- end -}}

{{/* The port Envoy Gateway's proxy pods listen on for a listener port: it shifts ports below 1024 by 10000. */}}
{{- define "loco-worker.gatewayPodPort" -}}
{{- $port := int . -}}
{{- if lt $port 1024 }}{{ add $port 10000 }}{{ else }}{{ $port }}{{ end -}}
{{- end -}}

{{- define "loco-worker.gatewayPodPorts" -}}
{{- list (include "loco-worker.gatewayPodPort" (include "loco-worker.gatewayHTTPPort" .)) (include "loco-worker.gatewayPodPort" (include "loco-worker.gatewayHTTPSPort" .)) | join "," -}}
{{- end -}}

{{/* The namespace of the Service that agent.controlPlaneAddress names; empty when the address names none. */}}
{{- define "loco-worker.controlPlaneNamespace" -}}
{{- $host := splitList ":" .Values.agent.controlPlaneAddress | first | trimSuffix ".cluster.local" -}}
{{- $labels := splitList "." $host -}}
{{- if and $host (eq (len $labels) 1) }}{{ .Release.Namespace }}
{{- else if and (eq (len $labels) 3) (eq (last $labels) "svc") }}{{ index $labels 1 }}
{{- end -}}
{{- end -}}

{{- define "loco-worker.gatewayClass" -}}
eg
{{- end -}}

{{- define "loco-worker.agentServiceAccount" -}}
{{- printf "%s-agent" .Release.Name -}}
{{- end -}}

{{- define "loco-worker.observabilityNamespace" -}}
{{- index .Values "workloadCollector" "namespaceOverride" -}}
{{- end -}}

{{- define "loco-worker.ingestTokenNamespaces" -}}
{{- list (include "loco-worker.observabilityNamespace" .) (index .Values "nodeCollector" "namespaceOverride") | uniq | join "," -}}
{{- end -}}

{{- define "loco-worker.collectorService" -}}
{{- index .Values "workloadCollector" "fullnameOverride" -}}
{{- end -}}

{{- define "loco-worker.agentKeySecret" -}}
{{- printf "%s-agent-key" .Release.Name -}}
{{- end -}}

{{- define "loco-worker.joinTokenSecret" -}}
{{- $token := .Values.agent.joinToken -}}
{{- if and $token.value $token.existingSecret -}}
{{- fail "set agent.joinToken.value or agent.joinToken.existingSecret, not both" -}}
{{- end -}}
{{- if $token.value -}}
{{- printf "%s-agent-join-token" .Release.Name -}}
{{- else -}}
{{- $token.existingSecret -}}
{{- end -}}
{{- end -}}

{{- define "loco-worker.labels" -}}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: {{ .Chart.Name }}
{{- end }}

{{- define "loco-worker.controllerLabels" -}}
{{ include "loco-worker.labels" . }}
app.kubernetes.io/name: loco-controller
{{- end }}

{{- define "loco-worker.buildControllerLabels" -}}
{{ include "loco-worker.labels" . }}
app.kubernetes.io/name: loco-build-controller
{{- end }}

{{- define "loco-worker.buildConfig" -}}
{{- omit .Values.builds "controller" "podSecurity" "createNamespace" | toJson }}
{{- end }}

{{- define "loco-worker.runsApps" -}}
{{- if has .Values.cluster.role (list "apps" "all") }}true{{ end }}
{{- end }}

{{- /* The agent reports cluster health from this controller: the Placement controller, or the build controller on a builds-only cluster. */ -}}
{{- define "loco-worker.healthController" -}}
{{- if include "loco-worker.runsApps" . }}{{ .Values.controller.name }}{{ else }}loco-build-controller{{ end }}
{{- end }}

{{- define "loco-worker.runsBuilds" -}}
{{- if has .Values.cluster.role (list "builds" "all") }}true{{ end }}
{{- end }}

{{- define "loco-worker.image" -}}
{{ .Values.controller.image.repository }}:{{ .Values.controller.image.tag }}
{{- end }}

{{/* The controller's volume backup settings as JSON, empty without backup storage. */}}
{{- define "loco-worker.volumeBackups" -}}
{{- $backups := .Values.volumes.backups -}}
{{- if $backups.endpoint -}}
{{- if not .Values.volumes.storageClassName -}}
{{- fail "volumes.backups.endpoint needs volumes.storageClassName" -}}
{{- end -}}
{{- range list "bucket" "region" "secretName" "snapshotClassName" -}}
{{- if not (get $backups .) -}}
{{- fail (printf "volumes.backups.endpoint needs volumes.backups.%s" .) -}}
{{- end -}}
{{- end -}}
{{- merge (dict "image" (include "loco-worker.image" .)) $backups | toJson -}}
{{- end -}}
{{- end }}

{{- define "loco-worker.registryAuth" -}}
{{- if eq .Values.registry.auth "token" -}}
{{- if .Values.registry.pullSecretName -}}
{{- fail "registry.pullSecretName applies only to registry.auth static; token mode copies the agent's Secrets" -}}
{{- end -}}
{{- if .Values.builds.pushSecretName -}}
{{- fail "builds.pushSecretName applies only to registry.auth static; token mode mounts the agent's Secrets" -}}
{{- end -}}
{{- end -}}
{{- .Values.registry.auth -}}
{{- end -}}

{{- define "loco-worker.spreadByNode" -}}
- maxSkew: 1
  topologyKey: kubernetes.io/hostname
  whenUnsatisfiable: ScheduleAnyway
  labelSelector:
    matchLabels:
      {{- toYaml . | nindent 6 }}
{{- end -}}

{{- define "loco-worker.objectStoreTracing" -}}
{{- if and .Values.objectStore.enabled .Values.global.platformTelemetry.enabled (gt (int .Values.objectStore.traceSamplingPercent) 0) -}}
true
{{- end -}}
{{- end -}}

{{- define "loco-worker.objectStoreTracePort" -}}
4319
{{- end -}}

{{- define "loco-worker.platformOTLPPort" -}}
4318
{{- end -}}

{{/* OTLP/HTTP endpoint of the cluster collector's platform pipelines, which Loco's controllers export to. */}}
{{- define "loco-worker.platformOTLPEndpoint" -}}
{{- printf "http://cluster-collector-platform.%s.svc:%s" (index .Values "clusterCollector" "namespaceOverride") (include "loco-worker.platformOTLPPort" .) -}}
{{- end -}}

{{/* A Loco component's OTLP endpoint and instance ID under platform telemetry; .env may not set those variables as well. */}}
{{- define "loco-worker.platformOTLPEnv" -}}
{{- if .root.Values.global.platformTelemetry.enabled -}}
{{- range $variable := .env -}}
{{- if regexMatch "^(OTEL_EXPORTER_OTLP_((TRACES|METRICS)_)?(ENDPOINT|HEADERS)|OTEL_RESOURCE_ATTRIBUTES)$" $variable.name -}}
{{- fail (printf "%s sets %s, which global.platformTelemetry sets" $.path $variable.name) -}}
{{- end -}}
{{- end -}}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ include "loco-worker.platformOTLPEndpoint" .root | quote }}
- name: LOCO_POD_UID
  valueFrom:
    fieldRef:
      fieldPath: metadata.uid
- name: LOCO_POD_NAME
  valueFrom:
    fieldRef:
      fieldPath: metadata.name
- name: OTEL_RESOURCE_ATTRIBUTES
  value: "service.instance.id=$(LOCO_POD_UID),loco.replica=$(LOCO_POD_NAME),k8s.namespace.name={{ .root.Release.Namespace }}"
{{- end -}}
{{- end -}}

{{- define "loco-worker.objectStore" -}}
loco-object-store
{{- end -}}

{{- define "loco-worker.objectStorePort" -}}
9000
{{- end -}}

{{/* The pool's S3 domain under one apps domain, s3.<region>.<apps domain>: path-style requests go to it and virtual-hosted ones to its subdomains. */}}
{{- define "loco-worker.objectStoreDomain" -}}
{{- printf "s3.%s.%s" (index . 0).Values.global.region (index . 1) -}}
{{- end -}}

{{/* The certificate of the bucket hosts under one apps domain, or of objectStore.hostname. */}}
{{- define "loco-worker.objectStoreCertificate" -}}
{{- printf "%s-s3-%s" (index . 0).Release.Name (index . 1) -}}
{{- end -}}

{{/* The Secret of the bucket hosts' certificate: objectStore.existingTLSSecret, else the chart's own Certificate. certManager.existingTLSSecret covers the app wildcard only. */}}
{{- define "loco-worker.objectStoreTLSSecret" -}}
{{- $values := (index . 0).Values -}}
{{- if $values.objectStore.existingTLSSecret -}}
{{- $values.objectStore.existingTLSSecret -}}
{{- else if $values.certManager.existingTLSSecret -}}
{{- fail "objectStore.enabled with certManager.existingTLSSecret needs objectStore.existingTLSSecret, a Secret covering objectStore.hostname, or s3.<region>.<app domain> and *.s3.<region>.<app domain> without one" -}}
{{- else -}}
{{- printf "%s-tls" (include "loco-worker.objectStoreCertificate" .) -}}
{{- end -}}
{{- end -}}

{{/* The Secret of the bare S3 address's certificate: objectStore.existingTLSSecret, else the chart's own Certificate. */}}
{{- define "loco-worker.objectStoreEndpointTLSSecret" -}}
{{- default (printf "%s-endpoint-tls" (include "loco-worker.objectStoreCertificate" .)) (index . 0).Values.objectStore.existingTLSSecret -}}
{{- end -}}
