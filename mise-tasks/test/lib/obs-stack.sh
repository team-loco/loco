root=$(git rev-parse --show-toplevel)
cd "$root"
chart=charts/loco-worker
control_plane_chart=charts/loco-control-plane
namespace=loco-system
control_plane_namespace=loco
control_plane_release=loco-control-plane
source mise-tasks/test/lib/testres.sh "loco-obs-$1"
proxy_pids=()
obs_cleanup() {
	if [ "${#proxy_pids[@]}" -gt 0 ]; then
		kill "${proxy_pids[@]}" >/dev/null 2>&1 || true
	fi
	testres_release
}
trap obs_cleanup EXIT
run_id=$testres_id
clickhouse=$run_id-clickhouse
workdir=$testres_lease
ready_attempts=60
ports=$(testres_ports 4) || exit $?
read -r ingest_port ingest_grpc_port ingest_http_port control_plane_port <<<"$ports"
failures=0

fail() {
	echo "FAIL: $1"
	failures=$((failures + 1))
}

query() {
	docker exec "$clickhouse" clickhouse-client -q "$1"
}

wait_for() {
	local what=$1
	shift
	for _ in $(seq "$ready_attempts"); do
		"$@" >/dev/null 2>&1 && return 0
		sleep 1
	done
	echo "$what did not happen within ${ready_attempts}s"
	return 1
}

# secret_value prints key $2 of the credential Secret $1 the control-plane chart names, with this run's credential.
credential=$(openssl rand -hex 32)
secret_value() {
	if [ "$2" != url ]; then
		echo "$credential"
		return
	fi
	local user
	user=$(SECRET="$1" yq '.clickhouse.clickhouse.users[] | select(.password_secret_name == strenv(SECRET)) | .name' \
		"$control_plane_chart/values.yaml")
	echo "clickhouse://$user:$credential@clickhouse:9000"
}

collector_config() {
	yq "select(.kind == \"ConfigMap\" and .metadata.name == \"$1\") | .data.relay" <<<"$manifest"
}

exporter_extensions() {
	yq '
		[.exporters[] | (.sending_queue.storage, .auth.authenticator) | select(. != null)] as $used |
		.extensions |= with_entries(select(.key as $name | $used | any_c(. == $name))) |
		.service.extensions = (.extensions | keys)'
}

region=obs-stack-region
ingest_endpoint=http://host.docker.internal:$ingest_http_port
manifest=$(helm template loco-worker "$chart" --namespace "$namespace" --set global.region="$region" --set global.domain.apps={apps.obs-stack.test} \
	--set global.exporter.endpoint="$ingest_endpoint" --set global.exporter.ingestToken.enabled=true --set agent.image.tag="$1" --set controller.image.tag="$1" \
	--set cluster.role=apps --set certManager.existingTLSSecret=unused --set global.platformTelemetry.enabled=false)
control_plane_manifest=$(helm template "$control_plane_release" "$control_plane_chart" \
	--namespace "$control_plane_namespace" --set obsProxy.image.tag="$1" --set platformTelemetry.region="$region" --set controlPlaneHostname=api.obs-stack.test \
	--set api.image.tag="$1" --set api.existingSecret=fixture-api-env --set ui.enabled=false --set certManager.enabled=false \
	--set clickhouse.enabled=true --set openbao.enabled=false \
	--set openbao.external.address=https://openbao.obs-stack.test:8200 --set openbao.external.caSecret.name=obs-stack-openbao-ca)
chi=$(yq -o json -I 0 'select(.kind == "ClickHouseInstallation")' <<<"$control_plane_manifest")
clickhouse_image=$(yq '.spec.templates.podTemplates[0].spec.containers[0].image' <<<"$chi")
collector_image=$(yq 'select(.kind == "StatefulSet" and .metadata.name == "workload-collector") | .spec.template.spec.containers[0].image' <<<"$manifest")
ingest_user=$(yq '.clickhouse.clickhouse.users[] | select(.grants[] | test("^GRANT INSERT")) | .name' "$control_plane_chart/values.yaml")
database=$(yq '.clickhouse.clickhouse.users[] | select(.grants[] | test("^GRANT INSERT")) | .grants[0] | sub("^.* ON ([^.]+)\..*$", "${1}")' "$control_plane_chart/values.yaml")
go run ./tools/pullimage "$clickhouse_image" "$collector_image"
yq '.spec.configuration.files["config.d/extra_config.xml"]' <<<"$chi" >"$workdir/extra_config.xml"
yq 'select(.kind == "ConfigMap" and .data."02-clickhouse-default-profile.xml" != null) | .data."02-clickhouse-default-profile.xml"' \
	<<<"$control_plane_manifest" >"$workdir/operator_default_profile.xml"

users=$(yq '.spec.configuration.users | keys | .[] | split("/") | .[0]' <<<"$chi" | sort -u | grep -vx default)
profiles=$(yq '.spec.configuration.profiles // {} | keys | .[] | split("/") | .[0]' <<<"$chi" | sort -u)
{
	echo "<clickhouse><profiles>"
	for profile in $profiles; do
		echo "<$profile>"
		PROFILE="$profile" yq '.spec.configuration.profiles | to_entries | .[] | select(.key | test("^" + strenv(PROFILE) + "/")) | (.key | sub("^[^/]+/"; "")) as $name | "<" + $name + ">" + .value + "</" + $name + ">"' <<<"$chi"
		echo "</$profile>"
	done
	echo "</profiles><users>"
	for user in $users; do
		secret=$(yq ".spec.configuration.users[\"$user/password\"].valueFrom.secretKeyRef.name" <<<"$chi")
		echo "<$user>"
		echo "<password>$(secret_value "$secret" password)</password>"
		echo "<networks><ip>$(yq ".spec.configuration.users[\"$user/networks/ip\"]" <<<"$chi")</ip></networks>"
		echo "<profile>$(yq ".spec.configuration.users[\"$user/profile\"] // \"default\"" <<<"$chi")</profile><quota>default</quota>"
		echo "<access_management>$(yq ".spec.configuration.users[\"$user/access_management\"]" <<<"$chi")</access_management>"
		echo "<grants>"
		yq ".spec.configuration.users[\"$user/grants/query\"][] | \"<query>\" + . + \"</query>\"" <<<"$chi"
		echo "</grants>"
		echo "</$user>"
	done
	echo "</users></clickhouse>"
} >"$workdir/loco_users.xml"

testres_add container "$clickhouse"
docker run -d --name "$clickhouse" -p 127.0.0.1::9000 \
	-e CLICKHOUSE_SKIP_USER_SETUP=1 \
	-v "$workdir/extra_config.xml:/etc/clickhouse-server/config.d/extra_config.xml:ro" \
	-v "$workdir/operator_default_profile.xml:/etc/clickhouse-server/users.d/operator_default_profile.xml:ro" \
	-v "$workdir/loco_users.xml:/etc/clickhouse-server/users.d/loco_users.xml:ro" \
	"$clickhouse_image" >/dev/null

if ! wait_for "ClickHouse start" query "SELECT 1"; then
	docker logs "$clickhouse" 2>&1 | tail -20
	exit 1
fi
query "SYSTEM FLUSH LOGS"
clickhouse_port=$(docker port "$clickhouse" 9000/tcp | head -1)

(cd observability-proxy && go build -o "$workdir/loco-obs-proxy" .)
go build -o "$workdir/ingesttoken" ./tools/ingesttoken
ingest_key=$workdir/ingest-key
openssl rand -out "$ingest_key" 32
token_directory=$(yq '.global.exporter.ingestToken.directory' "$chart/values.yaml")
token_key=$(yq '.global.exporter.ingestToken.secretKey' "$chart/values.yaml")
mkdir -p "$workdir/token"
ingest_cluster=$run_id
"$workdir/ingesttoken" -key "$ingest_key" -cluster "$ingest_cluster" >"$workdir/token/$token_key"
chmod -R a+rX "$workdir/token"

start_control_plane() {
	local workspaces
	workspaces=$(IFS=,; echo "$*")
	"$workdir/ingesttoken" -key "$ingest_key" -serve "127.0.0.1:$control_plane_port" -workspaces "$workspaces" \
		>"$workdir/control-plane.log" 2>&1 &
	proxy_pids+=($!)
}

# The ingest proxy exports its own metrics every second to itself, under the system tenant.
proxy_system_token=$(openssl rand -hex 32)
proxy_own_metrics=(SYSTEM_INGEST_TOKEN="$proxy_system_token"
	OTEL_EXPORTER_OTLP_METRICS_ENDPOINT="http://127.0.0.1:$ingest_http_port/v1/metrics"
	OTEL_EXPORTER_OTLP_METRICS_HEADERS="Authorization=Bearer%20$proxy_system_token" OTEL_METRIC_EXPORT_INTERVAL=1000)

# proxy_reported_since counts the proxy's own metric points, about records from this run's cluster, stamped
# after $1, a Unix time in seconds.
proxy_reported_since() {
	echo "SELECT count() FROM $database.otel_metrics_sum WHERE MetricName = 'loco.ingest.records'
		AND Attributes['loco.cluster.id'] = '$ingest_cluster' AND TimeUnix > toDateTime($1)"
}

# rejected_records prints how many records from this run's cluster the proxy has rejected for reason $1.
rejected_records() {
	query "SELECT max(Value) FROM $database.otel_metrics_sum WHERE MetricName = 'loco.ingest.rejected_records'
		AND Attributes['loco.cluster.id'] = '$ingest_cluster' AND Attributes['reason'] = '$1'"
}

start_proxy() {
	local role=$1 port=$2 env vars=()
	shift 2
	env=$(yq -o json -I 0 "select(.kind == \"Deployment\" and .metadata.name == \"$control_plane_release-obs-proxy-$role\") | .spec.template.spec.containers[0].env" <<<"$control_plane_manifest")
	for name in $(yq '.[] | select(has("value")) | .name' <<<"$env"); do
		vars+=("$name=$(NAME="$name" yq '.[] | select(.name == strenv(NAME)) | .value' <<<"$env")")
	done
	for name in $(yq '.[] | select(.valueFrom.secretKeyRef) | .name' <<<"$env"); do
		local secret key url
		secret=$(NAME="$name" yq '.[] | select(.name == strenv(NAME)) | .valueFrom.secretKeyRef.name' <<<"$env")
		key=$(NAME="$name" yq '.[] | select(.name == strenv(NAME)) | .valueFrom.secretKeyRef.key' <<<"$env")
		url=$(secret_value "$secret" "$key")
		vars+=("$name=${url%@*}@$clickhouse_port")
	done
	env "${vars[@]}" PORT="$port" "$@" "$workdir/loco-obs-proxy" >"$workdir/proxy-$role.log" 2>&1 &
	proxy_pids+=($!)
}

wait_for_proxy() {
	if ! wait_for "Observability proxy $1 readiness" curl -sf "http://127.0.0.1:$2/readyz"; then
		tail -20 "$workdir/proxy-$1.log"
		exit 1
	fi
}

start_proxy ingest "$ingest_port" "${proxy_own_metrics[@]}" OTLP_GRPC_PORT="$ingest_grpc_port" OTLP_HTTP_PORT="$ingest_http_port" \
	CONTROL_PLANE_URL="http://127.0.0.1:$control_plane_port"
wait_for_proxy ingest "$ingest_port"

start_collector() {
	local name=$run_id-$1 config=$2 mounts=()
	testres_add container "$name"
	for directory in $(yq '.extensions | with_entries(select(.key | test("^file_storage"))) | .[].directory' "$config"); do
		mounts+=("--tmpfs" "$directory")
	done
	docker run -d --name "$name" -p 127.0.0.1::4318 --add-host host.docker.internal:host-gateway \
		"${mounts[@]}" -v "$config:/etc/collector.yaml:ro" -v "$workdir/token:$token_directory:ro" \
		"$collector_image" --config /etc/collector.yaml >/dev/null
}

proxy_logs() {
	tail -20 "$workdir/proxy-ingest.log"
}

collector_logs() {
	docker logs "$run_id-$1" 2>&1 | tail -20
}

otlp_endpoint() {
	echo "http://$(docker port "$run_id-$1" 4318/tcp | head -1)"
}

send() {
	curl -sf -X POST -H 'Content-Type: application/json' "$1/v1/$2" -d "$3" >/dev/null
}

has_rows() {
	test "$(query "$1")" -gt 0
}
