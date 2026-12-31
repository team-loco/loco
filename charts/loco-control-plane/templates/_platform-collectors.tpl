{{- define "loco-control-plane.nodeLogs" -}}
{{- if and (hasKey .Subcharts "nodeCollector") .Values.platformTelemetry.logs.enabled -}}
true
{{- end -}}
{{- end -}}

{{- define "loco-control-plane.collectorLabels" -}}
{{- include "opentelemetry-collector.selectorLabels" (index .root.Subcharts .name) -}}
{{- end -}}

{{- define "loco-control-plane.collectorConfig" -}}
{{- $root := .root -}}
{{- $collector := index $root.Subcharts .name -}}
{{- $node := eq .name "nodeCollector" -}}
{{- $configTemplate := "opentelemetry-collector.deploymentConfig" -}}
{{- if $node -}}
{{- $configTemplate = "opentelemetry-collector.daemonsetConfig" -}}
{{- end -}}
{{- $config := include $configTemplate $collector | fromYaml -}}
{{- $settings := $root.Values.platformTelemetry -}}
{{- $exporter := $config.exporters.otlp_http -}}
{{- $_ := set $exporter "endpoint" $settings.exporter.endpoint -}}
{{- $_ := set $exporter "headers" $settings.exporter.headers -}}
{{- $exporters := dict "otlp_http" $exporter -}}
{{- $extensions := list "health_check" "file_storage/exporter" -}}
{{- if not $settings.exporter.endpoint -}}
{{- $_ := set $exporter "endpoint" (printf "http://%s-system-ingest.%s.svc" $root.Release.Name $root.Release.Namespace) -}}
{{- $_ := set $config.extensions "bearertokenauth/exporter" (dict "filename" "/etc/otelcol-exporter/token") -}}
{{- $_ := set $exporter "auth" (dict "authenticator" "bearertokenauth/exporter") -}}
{{- $extensions = append $extensions "bearertokenauth/exporter" -}}
{{- end -}}
{{- if $node -}}
{{- $_ := set $config.service "pipelines" (pick $config.service.pipelines "logs" "metrics") -}}
{{- $_ := set $config.receivers.kubelet_stats "collection_interval" $settings.collectionInterval -}}
{{- if $settings.logs.enabled -}}
{{- $extensions = append $extensions "file_storage" -}}
{{- $feedback := index $config.processors "filter/platform_feedback" -}}
{{- $_ := set $feedback "log_conditions" (concat $feedback.log_conditions $settings.logs.exclude) -}}
{{- with $root.Subcharts.clickhouse -}}
{{- $storageName := include "clickhouse.name" . -}}
{{- $_ := set $feedback "log_conditions" (append $feedback.log_conditions (printf "resource.attributes[\"service.name\"] == %s" ($storageName | toJson))) -}}
{{- end -}}
{{- $_ := set $config "receivers" (pick $config.receivers "file_log" "kubelet_stats") -}}
{{- else -}}
{{- $_ := set $config.service "pipelines" (pick $config.service.pipelines "metrics") -}}
{{- $_ := set $config "receivers" (pick $config.receivers "kubelet_stats") -}}
{{- end -}}
{{- else -}}
{{- $proxy := printf "%s-obs-proxy-ingest" $root.Release.Name -}}
{{- $deployments := dict (printf "%s-api" $root.Release.Name) "loco-api" (printf "%s-ui" $root.Release.Name) "loco-ui" $proxy "loco-obs-proxy" -}}
{{- $components := dict "k8s.deployment.name" $deployments "k8s.hpa.name" (dict $proxy "loco-obs-proxy") -}}
{{- $_ := set $config.processors "transform/platform_component" (include "loco-control-plane.componentTransform" $components | fromYaml) -}}
{{- $_ := set (index $config.processors "k8s_attributes/pod_uid") "filter" (dict "namespace" $root.Release.Namespace) -}}
{{- $_ := set $config.receivers.k8s_cluster "collection_interval" $settings.collectionInterval -}}
{{- $_ := set $config.receivers.k8s_cluster "node_conditions_to_report" $settings.nodeConditions -}}
{{- $_ := set $config.receivers.k8s_cluster "allocatable_types_to_report" $settings.allocatableTypes -}}
{{- if include "loco-control-plane.gatewayTracing" $root -}}
{{- $_ := set $exporters "otlp_http/gateway" (merge (index $config.exporters "otlp_http/gateway") (pick $exporter "endpoint" "headers" "auth")) -}}
{{- else -}}
{{- $_ := set $config "receivers" (omit $config.receivers "otlp") -}}
{{- $_ := set $config.service "pipelines" (omit $config.service.pipelines "traces") -}}
{{- end -}}
{{- end -}}
{{- $enabledExtensions := dict -}}
{{- range $extensions -}}
{{- $_ := set $enabledExtensions . (index $config.extensions .) -}}
{{- end -}}
{{- $_ := set $config "extensions" $enabledExtensions -}}
{{- $_ := set $config.service "extensions" $extensions -}}
{{- $_ := set $config "exporters" $exporters -}}
{{- $namespaces := list $root.Release.Namespace -}}
{{- range $name := list "nodeCollector" "clusterCollector" -}}
{{- if hasKey $root.Subcharts $name -}}
{{- $namespaces = append $namespaces (index $root.Values $name "namespaceOverride") -}}
{{- end -}}
{{- end -}}
{{- $patterns := list -}}
{{- range concat $settings.namespaces $namespaces | uniq -}}
{{- $patterns = append $patterns (regexQuoteMeta .) -}}
{{- end -}}
{{- $pattern := printf "^(%s)$" (join "|" $patterns) -}}
{{- $outside := printf "resource.attributes[\"k8s.namespace.name\"] != nil and not IsMatch(resource.attributes[\"k8s.namespace.name\"], %s)" ($pattern | toJson) -}}
{{- $_ := set $config.processors "filter/platform_namespace" (dict "error_mode" "propagate" "metric_conditions" (list $outside) "log_conditions" (list $outside)) -}}
{{- $attributes := list -}}
{{- range $key, $value := dict "loco.region" $settings.region "k8s.cluster.name" "control-plane" "loco.telemetry.scope" "platform" "loco.collection.interval" $settings.collectionInterval -}}
{{- $attributes = append $attributes (dict "key" $key "value" $value "action" "upsert") -}}
{{- end -}}
{{- $_ := set $config.processors "resource/platform" (dict "attributes" $attributes) -}}
{{- include "loco-control-plane.collectorSelfTelemetry" (dict "config" $config "collector" $collector "interval" $settings.collectionInterval) -}}
{{- $processors := dict -}}
{{- range $pipeline := $config.service.pipelines -}}
{{- range $pipeline.processors -}}
{{- $_ := set $processors . (index $config.processors .) -}}
{{- end -}}
{{- end -}}
{{- $_ := set $config "processors" $processors -}}
{{- toYaml $config -}}
{{- end -}}

{{/* The collector's own metrics: a periodic OTLP reader posts them to a loopback receiver whose pipeline exports them as platform telemetry. */}}
{{- define "loco-control-plane.collectorSelfTelemetry" -}}
{{- $endpoint := "127.0.0.1:8888" -}}
{{- $_ := set .config.receivers "otlp/self" (dict "protocols" (dict "http" (dict "endpoint" $endpoint))) -}}
{{- $resource := list (dict "name" "service.name" "value" (include "opentelemetry-collector.fullname" .collector)) (dict "name" "loco.replica" "value" "${env:OTEL_K8S_POD_NAME}") (dict "name" "k8s.node.name" "value" "${env:OTEL_K8S_NODE_NAME}") -}}
{{- $intervalMs := include "loco-control-plane.collectionIntervalMs" .interval -}}
{{- $reader := dict "periodic" (dict "interval" ($intervalMs | int) "exporter" (dict "otlp" (dict "protocol" "http/protobuf" "endpoint" (printf "http://%s/v1/metrics" $endpoint)))) -}}
{{- $_ := set .config.service "telemetry" (dict "resource" (dict "attributes" $resource) "metrics" (dict "readers" (list $reader))) -}}
{{- $kept := "^otelcol_(exporter_queue_size|exporter_queue_capacity|exporter_send_failed_.+|receiver_refused_.+|processor_memory_limiter_refused_.+|process_uptime)$" -}}
{{- $_ := set .config.processors "filter/self" (dict "error_mode" "propagate" "metric_conditions" (list (printf "not IsMatch(metric.name, %s)" ($kept | toJson)))) -}}
{{- $_ := set .config.service.pipelines "metrics/self" (dict "receivers" (list "otlp/self") "processors" (list "memory_limiter" "filter/self" "resource/platform") "exporters" (list "otlp_http")) -}}
{{- end -}}

{{/* platformTelemetry.collectionInterval in milliseconds, the unit a collector's metric reader takes. */}}
{{- define "loco-control-plane.collectionIntervalMs" -}}
{{- $interval := toString . -}}
{{- if not (regexMatch "^[0-9]+[sm]$" $interval) -}}
{{- fail (printf "platformTelemetry.collectionInterval %q must be whole seconds or minutes, such as 60s" $interval) -}}
{{- end -}}
{{- mul (trimSuffix "m" (trimSuffix "s" $interval) | int) (ternary 60000 1000 (hasSuffix "m" $interval)) -}}
{{- end -}}

{{/* Names the component of each Deployment and HorizontalPodAutoscaler, keyed by its name attribute, then its name. */}}
{{- define "loco-control-plane.componentTransform" -}}
{{- $statements := list -}}
{{- range $attribute, $workloads := . -}}
{{- range $workload, $component := $workloads -}}
{{- $statements = append $statements (printf "set(attributes[\"service.name\"], %s) where attributes[%s] == %s" ($component | toJson) ($attribute | toJson) ($workload | toJson)) -}}
{{- end -}}
{{- end -}}
{{- dict "error_mode" "propagate" "metric_statements" (list (dict "context" "resource" "statements" $statements)) | toYaml -}}
{{- end -}}
