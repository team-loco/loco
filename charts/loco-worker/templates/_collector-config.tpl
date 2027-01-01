{{- define "loco-worker.collectorConfig" -}}
{{- $collector := .collector -}}
{{- $template := "opentelemetry-collector.deploymentConfig" -}}
{{- if eq .name "nodeCollector" -}}
{{- $template = "opentelemetry-collector.daemonsetConfig" -}}
{{- end -}}
{{- $config := include $template $collector | fromYaml -}}
{{/* The subchart defines batch; only the persistent exporter queue buffers records. */}}
{{- $_ := unset $config.processors "batch" -}}
{{- if eq .name "workloadCollector" -}}
{{- $_ := set $config.processors "transform/platform_services" (include "loco-worker.platformServicesTransform" .root | fromYaml) -}}
{{/* Only the gateway's metrics and logs pass: k8s_attributes/connection sets this attribute from the label of the pod the connection comes from. */}}
{{- $notGateway := "resource.attributes[\"gateway.envoyproxy.io/owning-gateway-name\"] == nil" -}}
{{- $kept := list -}}
{{- range .root.Values.envoyProxy.metrics -}}
{{- $kept = append $kept (regexQuoteMeta .) -}}
{{- end -}}
{{- $unread := printf "not IsMatch(metric.name, %s)" (printf "^(%s)$" (join "|" $kept) | toJson) -}}
{{- $_ := set $config.processors "filter/gateway" (dict "error_mode" "propagate" "metric_conditions" (list $notGateway $unread) "log_conditions" (list $notGateway)) -}}
{{- range $signal := list "metrics" "logs" -}}
{{- $pipeline := index $config.service.pipelines $signal -}}
{{- $processors := list -}}
{{- range $pipeline.processors -}}
{{- $processors = append $processors . -}}
{{- if eq . "k8s_attributes/connection" -}}
{{- $processors = append $processors "filter/gateway" -}}
{{- end -}}
{{- end -}}
{{- $_ := set $pipeline "processors" $processors -}}
{{- end -}}
{{- end -}}
{{- if eq .name "nodeCollector" -}}
{{- $metadata := index $config.processors "k8s_attributes/pod_uid" -}}
{{/* Existing stdout files must not outrun the initial pod identity lookup. */}}
{{- $_ := set $metadata "wait_for_metadata" true -}}
{{- $_ := set $metadata.extract "labels" (append $metadata.extract.labels (dict "from" "pod" "key" "loco.io/platform-log-owner" "tag_name" "loco.platform.log.owner")) -}}
{{/* The volume a replica mounts, for transform/volumes. transform/workload_logs deletes every k8s.pod. attribute of a log. */}}
{{- $_ := set $metadata.extract "labels" (append $metadata.extract.labels (dict "from" "pod" "key" "loco.io/volume-id" "tag_name" "k8s.pod.volume.id")) -}}
{{- $_ := set $config.processors "filter/control_plane_logs" (dict "error_mode" "propagate" "log_conditions" (list "resource.attributes[\"loco.platform.log.owner\"] == \"control-plane\"")) -}}
{{- $processors := list -}}
{{- range $config.service.pipelines.logs.processors -}}
{{- $processors = append $processors . -}}
{{- if eq . "k8s_attributes/pod_uid" -}}
{{- $processors = append $processors "filter/control_plane_logs" -}}
{{- end -}}
{{- end -}}
{{- $_ := set $config.service.pipelines.logs "processors" $processors -}}
{{- end -}}
{{- $settings := .root.Values.global.platformTelemetry -}}
{{- if eq .name "nodeCollector" -}}
{{- $feedback := index $config.processors "filter/platform_feedback" -}}
{{- $_ := set $feedback "log_conditions" (concat $feedback.log_conditions $settings.logs.exclude) -}}
{{- end -}}
{{- $export := .root.Values.global.exporter -}}
{{- $invalidTopology := and $settings.enabled (eq .name "clusterCollector") (or (ne (int $collector.Values.replicaCount) 1) $collector.Values.autoscaling.enabled) -}}
{{- if $invalidTopology -}}
{{- fail "platform telemetry requires one clusterCollector replica with autoscaling disabled" -}}
{{- end -}}
{{- if and (eq .name "workloadCollector") $collector.Values.autoscaling.enabled -}}
{{- fail "workloadCollector runs a fixed replica count; autoscaling would strand the queues of removed replicas" -}}
{{- end -}}
{{- if and $settings.platformOnly (not $settings.enabled) -}}
{{- fail "global.platformTelemetry.platformOnly requires platformTelemetry.enabled" -}}
{{- end -}}
{{- $queueStorage := "file_storage/exporter" -}}
{{- $exporter := dict "endpoint" (required "global.exporter.endpoint is required" $export.endpoint) "headers" $export.headers "sending_queue" (dict "enabled" true "storage" $queueStorage "num_consumers" $export.queue.num_consumers "sizer" $export.queue.sizer "queue_size" $export.queue.queue_size "block_on_overflow" $export.queue.block_on_overflow "batch" $export.queue.batch) "retry_on_failure" (merge (dict "enabled" true) $export.retry) -}}
{{/* A queue file keeps its largest size until compaction rewrites it. */}}
{{- $compaction := dict "on_rebound" true "cleanup_on_start" true "directory" $export.queue.directory -}}
{{- $extensions := dict $queueStorage (dict "directory" $export.queue.directory "compaction" $compaction) -}}
{{- if $export.ingestToken.enabled -}}
{{- $authenticator := "bearertokenauth/exporter" -}}
{{- $_ := set $extensions $authenticator (dict "filename" (printf "%s/%s" $export.ingestToken.directory $export.ingestToken.secretKey)) -}}
{{- $_ := set $exporter "auth" (dict "authenticator" $authenticator) -}}
{{- end -}}
{{- $_ := set $config "extensions" (merge (default dict $config.extensions) $extensions) -}}
{{- $_ := set $config.service "extensions" (concat (default list $config.service.extensions) (keys $extensions | sortAlpha) | uniq) -}}
{{- $exporterName := "otlp_http" -}}
{{- $_ := set $config "exporters" (dict $exporterName $exporter) -}}
{{- $platformExporter := $exporterName -}}
{{- if $settings.enabled -}}
{{- if $settings.exporter.endpoint -}}
{{- $platformExporter = "otlp_http/platform" -}}
{{- $own := omit $exporter "auth" -}}
{{- $_ := set $own "endpoint" $settings.exporter.endpoint -}}
{{- $_ := set $own "headers" $settings.exporter.headers -}}
{{- $_ := set $config.exporters $platformExporter $own -}}
{{- end -}}
{{- if and $settings.platformOnly (index .root.Values "workloadCollector" "enabled") -}}
{{- fail "platformOnly requires workloadCollector.enabled=false" -}}
{{- end -}}
{{- $attributes := list -}}
{{- range $key, $value := dict "loco.installation.id" $settings.installation "k8s.cluster.name" $settings.cluster "deployment.environment.name" $settings.environment "loco.region" .root.Values.global.region "loco.telemetry.scope" "platform" "loco.collection.interval" $settings.collectionInterval -}}
{{- if $value -}}
{{- $attributes = append $attributes (dict "key" $key "value" $value "action" "upsert") -}}
{{- end -}}
{{- end -}}
{{- $_ := set $config.processors "resource/platform" (dict "attributes" $attributes) -}}
{{- include "loco-worker.collectorSelfTelemetry" (dict "config" $config "collector" $collector "interval" $settings.collectionInterval) -}}
{{- if ne .name "workloadCollector" -}}
{{- $namespaces := list -}}
{{- $chartNamespaces := list .root.Release.Namespace -}}
{{- range $collectorName := list "workloadCollector" "nodeCollector" "clusterCollector" -}}
{{- $chartNamespaces = append $chartNamespaces (index $.root.Values $collectorName "namespaceOverride") -}}
{{- end -}}
{{- range concat $settings.namespaces $chartNamespaces | uniq -}}
{{- $namespaces = append $namespaces (regexQuoteMeta .) -}}
{{- end -}}
{{- $pattern := printf "^(%s)$" (join "|" $namespaces) -}}
{{- $filter := printf "resource.attributes[\"k8s.namespace.name\"] != nil and not IsMatch(resource.attributes[\"k8s.namespace.name\"], %s)" ($pattern | toJson) -}}
{{- $_ := set $config.processors "filter/platform" (dict "error_mode" "propagate" "metric_conditions" (list $filter "IsMatch(metric.name, \"^k8s\\\\.volume\\\\.\")") "log_conditions" (list "resource.attributes[\"k8s.namespace.name\"] == nil" $filter)) -}}
{{- $platformLabel := dict "from" "pod" "key" "app.kubernetes.io/name" "tag_name" "loco.platform.service.name" -}}
{{- $podIdentity := "k8s_attributes/platform" -}}
{{- $receivers := list "k8s_cluster" -}}
{{- if eq .name "nodeCollector" -}}
{{/* One kubelet receiver fans out to the disjoint platform and workload namespace filters. */}}
{{- $receivers = list "kubelet_stats" -}}
{{- $_ := set $config.receivers.kubelet_stats "collection_interval" $settings.collectionInterval -}}
{{/* Checkpoints resume known files; new files include startup logs already on disk. */}}
{{- $_ := set (index $config.receivers "file_log") "start_at" "beginning" -}}
{{/* One file receiver fans out to disjoint platform and workload namespace filters. */}}
{{- $podMetadata := deepCopy (index $config.processors "k8s_attributes/pod_uid") -}}
{{- $_ := set $podMetadata.extract "labels" (append $podMetadata.extract.labels $platformLabel) -}}
{{- $_ := set $config.processors $podIdentity $podMetadata -}}
{{- $_ := set $config.processors "filter/workload_logs" (dict "error_mode" "propagate" "log_conditions" (list (printf "resource.attributes[\"k8s.namespace.name\"] != nil and IsMatch(resource.attributes[\"k8s.namespace.name\"], %s)" ($pattern | toJson)))) -}}
{{/* Namespace routing reads k8s.namespace.name before transform/workload_logs deletes it. */}}
{{- if not (has "transform/workload_logs" $config.service.pipelines.logs.processors) -}}
{{- fail "nodeCollector's logs pipeline needs transform/workload_logs, which filter/workload_logs runs before" -}}
{{- end -}}
{{- $processors := list -}}
{{- range $config.service.pipelines.logs.processors -}}
{{- if eq . "transform/workload_logs" -}}
{{- $processors = append $processors "filter/workload_logs" -}}
{{- end -}}
{{- $processors = append $processors . -}}
{{- end -}}
{{- $_ := set $config.service.pipelines.logs "processors" $processors -}}
{{- if $settings.logs.enabled -}}
{{- $_ := set $config.service.pipelines "logs/platform" (dict "receivers" (list "file_log") "processors" (list "memory_limiter" $podIdentity "filter/platform" "filter/control_plane_logs" "transform/log_fields" "transform/replica" "transform/platform_log" "filter/platform_feedback" "resource/platform")) -}}
{{- end -}}
{{- $excluded := index $config.receivers "file_log" "exclude" | default list -}}
{{- range $collectorName := list "nodeCollector" "workloadCollector" "clusterCollector" -}}
{{- if index $.root.Values $collectorName "enabled" -}}
{{- $other := index $.root.Subcharts $collectorName -}}
{{- $excluded = append $excluded (printf "/var/log/pods/%s_%s*_*/*/*.log" (include "opentelemetry-collector.namespace" $other) (include "opentelemetry-collector.fullname" $other)) -}}
{{- end -}}
{{- end -}}
{{- $_ := set (index $config.receivers "file_log") "exclude" ($excluded | uniq) -}}

{{- else -}}
{{- $receivers = list "k8s_cluster" "otlp/platform" -}}
{{- $podUID := index $config.processors "k8s_attributes/pod_uid" -}}
{{- $_ := set $config.processors $podIdentity (dict "passthrough" false "pod_association" $podUID.pod_association "extract" (dict "metadata" (list "k8s.pod.uid") "labels" (list $platformLabel))) -}}
{{- $_ := set $config.receivers "otlp/platform" (dict "protocols" (dict "http" (dict "endpoint" (printf "${env:MY_POD_IP}:%v" (include "loco-worker.platformOTLPPort" .root))))) -}}
{{- $_ := set $config.receivers "prometheus/capacity" (include "loco-worker.capacityScrape" .root | fromYaml) -}}
{{- $_ := set $config.service.pipelines "metrics/capacity" (dict "receivers" (list "prometheus/capacity") "processors" (list "memory_limiter" "resource/platform")) -}}
{{- $_ := set $config.service.pipelines "traces/platform" (dict "receivers" (list "otlp/platform") "processors" (list "memory_limiter" "resource/platform")) -}}
{{- if include "loco-worker.objectStoreTracing" .root -}}
{{- include "loco-worker.objectStoreTracePipeline" (dict "config" $config "root" .root) -}}
{{- end -}}
{{- $_ := set $config.receivers.k8s_cluster "collection_interval" $settings.collectionInterval -}}
{{- $_ := set $config.receivers.k8s_cluster "node_conditions_to_report" $settings.nodeConditions -}}
{{- $_ := set $config.receivers.k8s_cluster "allocatable_types_to_report" $settings.allocatableTypes -}}
{{- $_ := set $config.processors "transform/platform_event" (dict "error_mode" "propagate" "log_statements" (list (dict "context" "log" "statements" (list "set(resource.attributes[\"k8s.namespace.name\"], body[\"object\"][\"metadata\"][\"namespace\"]) where IsMap(body) and IsMap(body[\"object\"])" "set(resource.attributes[\"k8s.namespace.name\"], body[\"metadata\"][\"namespace\"]) where IsMap(body) and IsMap(body[\"metadata\"])")))) -}}
{{- $_ := set $config.service.pipelines "logs/platform" (dict "receivers" (list "k8sobjects") "processors" (list "memory_limiter" "transform/platform_event" "filter/platform" "resource/platform")) -}}
{{- end -}}
{{- $components := dict .root.Values.controller.name "loco-controller" "loco-build-controller" "loco-build-controller" -}}
{{- $_ := set $config.processors "transform/platform_component" (include "loco-worker.componentTransform" $components | fromYaml) -}}
{{/* The object store exports hundreds of series per bucket; Loco reads each bucket's usage and the pool's health. */}}
{{- $objectStoreMetrics := "^rustfs_(bucket_usage_(usage_bytes|objects_total)|cluster_health_drives_(online|offline)_count|cluster_erasure_set_(read|write)_health|cluster_capacity_(usable_total|free)_bytes)$" -}}
{{/* Every pool pod exports every bucket's usage; the first pod's copy is kept. */}}
{{- $firstPod := printf "%s-0" (include "loco-worker.objectStore" .root) -}}
{{- $unread := printf "resource.attributes[\"rustfs.node\"] != nil and not IsMatch(metric.name, %s)" ($objectStoreMetrics | toJson) -}}
{{- $copies := printf "IsMatch(metric.name, \"^rustfs_bucket_usage_\") and resource.attributes[\"k8s.pod.name\"] != %s" ($firstPod | toJson) -}}
{{- $_ := set $config.processors "filter/object_store" (dict "error_mode" "propagate" "metric_conditions" (list $unread $copies)) -}}
{{- $_ := set $config.service.pipelines "metrics/platform" (dict "receivers" $receivers "processors" (list "memory_limiter" "filter/object_store" "filter/platform" $podIdentity "transform/platform_component" "transform/replica" "resource/platform")) -}}
{{- if eq $platformExporter $exporterName -}}
{{/* The platform pipeline stores node, cluster and platform-namespace metrics; the application pipeline keeps the rest. */}}
{{- $_ := set $config.processors "filter/platform_copies" (dict "error_mode" "propagate" "metric_conditions" (list (printf "resource.attributes[\"k8s.namespace.name\"] == nil or IsMatch(resource.attributes[\"k8s.namespace.name\"], %s)" ($pattern | toJson)))) -}}
{{- $processors := $config.service.pipelines.metrics.processors -}}
{{- $_ := set $config.service.pipelines.metrics "processors" (concat (list (first $processors) "filter/platform_copies") (rest $processors)) -}}
{{- end -}}
{{- end -}}
{{- if $settings.platformOnly -}}
{{- $pipelines := pick $config.service.pipelines "metrics/platform" "metrics/capacity" "metrics/self" "logs/platform" "traces/platform" "traces/object_store" -}}
{{- $_ := set $config.service "pipelines" $pipelines -}}
{{- end -}}
{{- end -}}
{{- range $name, $pipeline := $config.service.pipelines -}}
{{- $_ := set $pipeline "exporters" (list (ternary $platformExporter $exporterName (or (hasSuffix "/platform" $name) (has $name (list "metrics/capacity" "metrics/self" "traces/object_store"))))) -}}
{{- end -}}
{{- toYaml $config -}}
{{- end -}}

{{/* The collector's own metrics: a periodic OTLP reader posts them to a loopback receiver whose pipeline exports them as platform telemetry. */}}
{{- define "loco-worker.collectorSelfTelemetry" -}}
{{- $endpoint := "127.0.0.1:8888" -}}
{{- $_ := set .config.receivers "otlp/self" (dict "protocols" (dict "http" (dict "endpoint" $endpoint))) -}}
{{- $resource := list (dict "name" "service.name" "value" (include "opentelemetry-collector.fullname" .collector)) (dict "name" "loco.replica" "value" "${env:OTEL_K8S_POD_NAME}") (dict "name" "k8s.node.name" "value" "${env:OTEL_K8S_NODE_NAME}") -}}
{{- $interval := toString .interval -}}
{{- $intervalMs := mul (trimSuffix "m" (trimSuffix "s" $interval) | int) (ternary 60000 1000 (hasSuffix "m" $interval)) -}}
{{- $reader := dict "periodic" (dict "interval" $intervalMs "exporter" (dict "otlp" (dict "protocol" "http/protobuf" "endpoint" (printf "http://%s/v1/metrics" $endpoint)))) -}}
{{- $_ := set .config.service "telemetry" (dict "resource" (dict "attributes" $resource) "metrics" (dict "readers" (list $reader))) -}}
{{- $kept := "^otelcol_(exporter_queue_size|exporter_queue_capacity|exporter_send_failed_.+|receiver_refused_.+|processor_memory_limiter_refused_.+|process_uptime)$" -}}
{{- $_ := set .config.processors "filter/self" (dict "error_mode" "propagate" "metric_conditions" (list (printf "not IsMatch(metric.name, %s)" ($kept | toJson)))) -}}
{{- $_ := set .config.service.pipelines "metrics/self" (dict "receivers" (list "otlp/self") "processors" (list "memory_limiter" "filter/self" "resource/platform")) -}}
{{- end -}}

{{/* Names the component of pod state by its app.kubernetes.io/name label and of each Deployment by its name. */}}
{{- define "loco-worker.componentTransform" -}}
{{- $statements := list
  "set(attributes[\"service.name\"], attributes[\"loco.platform.service.name\"]) where attributes[\"loco.platform.service.name\"] != nil"
  "delete_key(attributes, \"loco.platform.service.name\")"
-}}
{{- range $workload, $component := . -}}
{{- $statements = append $statements (printf "set(attributes[\"service.name\"], %s) where attributes[\"k8s.deployment.name\"] == %s" ($component | toJson) ($workload | toJson)) -}}
{{- end -}}
{{- dict "error_mode" "propagate" "metric_statements" (list (dict "context" "resource" "statements" $statements)) | toYaml -}}
{{- end -}}

{{/* Marks the records of platformServices.names with loco.platform.component and drops the listed attributes from them. */}}
{{- define "loco-worker.platformServicesTransform" -}}
{{- $settings := .Values.platformServices -}}
{{- $names := list -}}
{{- range $settings.names -}}
{{- $name := tpl . $ -}}
{{- if not $name -}}
{{- fail "platformServices.names entries must render to a service name" -}}
{{- end -}}
{{- $names = append $names (regexQuoteMeta $name) -}}
{{- end -}}
{{- $mark := "loco.platform.component" -}}
{{- $resource := list -}}
{{- range $settings.resourceAttributes -}}
{{- $resource = append $resource (printf "delete_matching_keys(attributes, %s)" (toJson .)) -}}
{{- end -}}
{{- $resource = append $resource (printf "set(attributes[%s], attributes[\"service.name\"])" (toJson $mark)) -}}
{{- $resourceGroup := dict "context" "resource" "conditions" (list (printf "IsMatch(attributes[\"service.name\"], %s)" (printf "^(%s)$" (join "|" $names) | toJson))) "statements" $resource -}}
{{- $record := list -}}
{{- range $settings.recordAttributes -}}
{{- $record = append $record (printf "delete_matching_keys(attributes, %s)" (toJson .)) -}}
{{- end -}}
{{- $marked := list (printf "resource.attributes[%s] != nil" (toJson $mark)) -}}
{{- $transform := dict "error_mode" "ignore" "metric_statements" (list $resourceGroup) -}}
{{- $_ := set $transform "log_statements" (list $resourceGroup (dict "context" "log" "conditions" $marked "statements" $record)) -}}
{{- $_ := set $transform "trace_statements" (list $resourceGroup (dict "context" "span" "conditions" $marked "statements" $record)) -}}
{{- toYaml $transform -}}
{{- end -}}

{{/* Keep raw RustFS traces off the general OTLP endpoint, including during rolling upgrades. */}}
{{- define "loco-worker.objectStoreTracePipeline" -}}
{{- $address := printf "${env:MY_POD_IP}:%s" (include "loco-worker.objectStoreTracePort" .root) -}}
{{- $_ := set .config.receivers "otlp/object_store" (dict "protocols" (dict "http" (dict "endpoint" $address))) -}}
{{- $processors := `
filter/object_store_http:
  error_mode: propagate
  trace_conditions:
    - 'span.name != "http-request"'
    - 'IsMatch(span.attributes["method"], "^(GET|HEAD)$") and IsMatch(span.attributes["uri"], "^(/health(/(live|ready))?|/minio/health/(live|ready|cluster(/read)?))([?].*)?$")'
    - 'not IsMatch(span.attributes["method"], "^(GET|HEAD|POST|PUT|DELETE|OPTIONS|PATCH)$")'
    - 'Len(span.links) > 0'
    - 'spanevent.name != nil'
transform/object_store_http:
  error_mode: propagate
  trace_statements:
    - 'keep_keys(resource.attributes, ["service.name", "service.version", "k8s.pod.name"])'
    - 'keep_keys(span.attributes, ["method", "status_code"])'
    - 'set(span.status.message, "")'
    - 'set(span.trace_state, "")'
    - 'set(span.kind, SPAN_KIND_SERVER)'
` | fromYaml -}}
{{- $_ := merge .config.processors $processors -}}
{{- $_ := set .config.service.pipelines "traces/object_store" (dict "receivers" (list "otlp/object_store") "processors" (list "memory_limiter" "filter/object_store_http" "transform/object_store_http" "resource/platform")) -}}
{{- end -}}
