import { create, toBinary } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BadRequestSchema, ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import {
	ObservabilityService,
	TraceSpanSchema,
	TraceStatus,
	type GetTraceResponse,
	type TraceSpan,
} from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { onTestFinished } from "vitest";
import { page } from "vitest/browser";
import { toast } from "@/lib/toast";
import { Toaster } from "@/components/design/Sonner";
import { ThemeContext } from "@/lib/theme-context";
import { useEnvironmentInUrl } from "@/hooks/useEnvironment";
import { ContextProvider } from "@/context/ContextProvider";
import { Observability } from "@/pages/Observability";
import { spanError, spanStart } from "@/pages/observability/traces";
import { FakeApi, renderApp, SignedInPreferences, staticTheme } from "../fixture";

export const traceId = "4bf92f3577b34da6a3ce929d0e0e4736";
export const linkedTrace = "1".repeat(32);
export const linkedSpan = "2".repeat(16);
export const rootName = "POST /api/checkout";
export const drawer = () => page.getByRole("dialog", { name: rootName, exact: true });
export const flame = () => drawer().getByRole("region", { name: "Flame graph" });
export const traceRow = () => page.getByRole("row", { name: `Open trace ${rootName}`, exact: true });
export const start = Date.now() - 600_000;
export const stamp = (offset: number) => {
	const timestamp = timestampFromMs(start + Math.floor(offset));
	timestamp.nanos += Math.round((offset - Math.floor(offset)) * 1_000_000);
	return timestamp;
};
export const stack =
	"TimeoutError: Authorization timed out\n    at authorize (payments.ts:42:7)\n    at checkout (checkout.ts:18:3)";

export function traceSpans(): TraceSpan[] {
	const rows: [string, string, string, string, number, number][] = [
		["0001", "", "frontend-proxy", rootName, 0, 427.6],
		["0002", "0001", "frontend", rootName, 1.2, 424.1],
		["0003", "0002", "checkout", "oteldemo.CheckoutService/PlaceOrder", 5.3, 412],
		["0004", "0003", "cart", "GetCart", 8.4, 24.5],
		["0005", "0004", "valkey", "GET cart:session", 10.1, 7.8],
		["0006", "0003", "product-catalog", "GetProduct · OLJCESPC7Z", 34.1, 18.9],
		["0007", "0003", "currency", "Convert · USD → EUR", 58.7, 12.4],
		["0008", "0003", "shipping", "GetQuote", 76.3, 86.2],
		["0009", "0008", "quote", "POST /quote", 79.5, 71.4],
		["000a", "0003", "payment", "Charge · attempt 1", 166.8, 96.1],
		["000b", "000a", "payment", "POST /payments/authorize", 168.2, 91.7],
		["000c", "0003", "payment", "Charge · attempt 2", 275.2, 78.6],
		["000d", "0003", "email", "SendOrderConfirmation", 357.4, 45.2],
		["000e", "0003", "cart", "EmptyCart", 405.1, 8.6],
	];
	const spans = rows.map(([id, parent, service, name, offset, duration]) => {
		let statusCode = "Ok";
		if (id === "000a" || id === "000b") statusCode = "Error";
		if (id === "000e") statusCode = "Unset";
		return create(TraceSpanSchema, {
			traceId,
			spanId: id.padStart(16, "0"),
			parentSpanId: parent === "" ? "" : parent.padStart(16, "0"),
			serviceName: service,
			name,
			kind: "Server",
			startTime: stamp(offset),
			durationNanos: BigInt(Math.round(duration * 1_000_000)),
			statusCode,
			statusMessage: id === "000b" ? "Payment authorization timed out after 90 ms" : "",
			spanAttributes:
				id === "000b"
					? {
							"http.request.method": "POST",
							"http.response.status_code": "504",
							"server.address": "payments.internal",
							"payment.attempt": "1",
						}
					: { "rpc.system": "grpc", "rpc.service": `oteldemo.${service}Service` },
			resourceAttributes: {
				"service.name": service,
				"service.version": "2.1.0",
				"deployment.environment.name": "production",
				"cloud.region": "us-ca-1",
			},
			scopeName: "@opentelemetry/instrumentation-http",
			scopeVersion: "0.210.0",
		});
	});
	spans[0]!.startTime = { ...stamp(0), nanos: stamp(0).nanos + 123 };
	spans[10]!.events = [
		{
			name: "retry.scheduled",
			timestamp: stamp(180.6),
			attributes: { attempt: "1" },
			$typeName: "loco.observability.v1.TraceSpanEvent",
		},
		{
			name: "exception",
			timestamp: stamp(258.2),
			attributes: {
				"exception.type": "TimeoutError",
				"exception.message": "Authorization timed out",
				"exception.stacktrace": stack,
			},
			$typeName: "loco.observability.v1.TraceSpanEvent",
		},
	];
	spans[11]!.links = [
		{
			traceId,
			spanId: spans[5]!.spanId,
			attributes: { "link.reason": "retry" },
			$typeName: "loco.observability.v1.TraceSpanLink",
		},
		{ traceId: linkedTrace, spanId: linkedSpan, attributes: {}, $typeName: "loco.observability.v1.TraceSpanLink" },
	];
	return spans;
}

export const gatewayName = "loco-gateway";

/** The demo trace with every span in resource checkout, behind two spans of Loco's gateway that routes to it. */
export function gatewayTraceSpans(): TraceSpan[] {
	const gateway = (id: string, parent: string, name: string, offset: number, duration: number) =>
		create(TraceSpanSchema, {
			traceId,
			spanId: id.padStart(16, "0"),
			parentSpanId: parent === "" ? "" : parent.padStart(16, "0"),
			serviceName: gatewayName,
			resourceId: "res-1",
			name,
			kind: parent === "" ? "Server" : "Client",
			startTime: stamp(offset),
			durationNanos: BigInt(Math.round(duration * 1_000_000)),
			statusCode: "Unset",
			resourceAttributes: { "service.name": gatewayName, "loco.platform.component": gatewayName },
		});
	const app = traceSpans().map((span) =>
		create(TraceSpanSchema, {
			...span,
			resourceId: "res-1",
			parentSpanId: span.parentSpanId || "f2".padStart(16, "0"),
		}),
	);
	return [gateway("f1", "", "POST", -2, 431), gateway("f2", "f1", "POST upstream", -1, 429), ...app];
}

/** A GetTrace response holding the whole trace. */
export function wholeTrace(spans: TraceSpan[]) {
	const starts = spans.map(spanStart).toSorted((a, b) => Number(a - b));
	const ends = spans.map((span) => spanStart(span) + span.durationNanos).toSorted((a, b) => Number(b - a));
	return {
		spans,
		spanCount: BigInt(spans.length),
		durationNanos: ends[0]! - starts[0]!,
		errorCount: BigInt(spans.filter(spanError).length),
	};
}

export function traceApi(
	spans = traceSpans(),
	response: Partial<Omit<GetTraceResponse, "$typeName" | "$unknown" | "spans">> = {},
) {
	const summaries = [
		rootName,
		"GET /api/products",
		"GetRecommendations",
		"GetProduct",
		"GET /cart",
		"Convert · USD → EUR",
		"GET",
	].map((name, index) => ({
		traceId: index === 0 ? traceId : (index + 100).toString(16).padStart(32, "0"),
		rootSpanName: name,
		httpPath: index === 6 ? "/quote" : "",
		httpPathSource: index === 6 ? "http.route" : "",
		serviceName: spans[0]!.serviceName,
		startTime: spans[0]!.startTime,
		durationNanos: 427_600_000n,
		status: index === 0 ? TraceStatus.ERROR : TraceStatus.OK,
		spanCount: BigInt(index === 0 ? spans.length : 1),
	}));
	const api = new FakeApi()
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-production", slug: "production", name: "production" },
					{ id: "env-staging", slug: "staging", name: "staging" },
				],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				historyRetention: { events: { seconds: 86400n } },
				countLimits: { traceRetentionDays: 1, logRetentionDays: 1, metricRetentionDays: 1 },
			}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: { id: "ws-1", effectiveRetention: { traceDays: 1, logDays: 1, metricDays: 1 } },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({
				resources: [{ id: "res-1", workspaceId: "ws-1", name: "checkout", slug: "checkout" }],
			}),
		})
		.on(EventService, { listEvents: () => ({ events: [] }) })
		.on(ObservabilityService, {
			listTraces: (req) => ({
				summaries: req.params!.query.includes("status:error") ? summaries.slice(0, 1) : summaries,
			}),
			queryTraceBuckets: () => ({
				total: { traceCount: 7n, errorCount: 1n, p50DurationNanos: 42_000_000n, p95DurationNanos: 360_000_000n },
			}),
			getTrace: (req) =>
				req.params!.traceId === linkedTrace
					? wholeTrace([
							create(TraceSpanSchema, {
								...spans[5]!,
								traceId: linkedTrace,
								spanId: linkedSpan,
								parentSpanId: "",
								name: "Linked product lookup",
							}),
						])
					: { ...wholeTrace(spans), ...response },
			queryLogs: () => ({ entries: [] }),
		});
	return { api, spans, summaries };
}

function TracePage() {
	useEnvironmentInUrl();
	return <Observability />;
}

export async function renderTraces(api: FakeApi, query = "") {
	onTestFinished(() => {
		toast.dismiss();
	});
	history.replaceState(null, "", "/org/org-1/wks/ws-1/observability");
	const params = new URLSearchParams({ view: "traces" });
	for (const [key, value] of new URLSearchParams(query)) params.set(key, value);
	return await renderApp(
		<ContextProvider>
			<ThemeContext value={staticTheme}>
				<SignedInPreferences>
					<TracePage />
					<Toaster />
				</SignedInPreferences>
			</ThemeContext>
		</ContextProvider>,
		{
			api,
			path: "/org/:orgId/wks/:workspaceId/observability",
			route: `/org/org-1/wks/ws-1/observability?${params}`,
		},
	);
}

/** The API's rejection of a query it can't parse. */
export function syntaxError(message: string, position: number) {
	const error = new ConnectError(message, Code.InvalidArgument);
	const violation = create(BadRequestSchema, {
		fieldViolations: [{ field: "query", description: message }],
	});
	const info = create(ErrorInfoSchema, {
		reason: "QUERY_SYNTAX",
		metadata: { position: String(position) },
	});
	error.details.push(
		{ type: BadRequestSchema.typeName, value: toBinary(BadRequestSchema, violation) },
		{ type: ErrorInfoSchema.typeName, value: toBinary(ErrorInfoSchema, info) },
	);
	return error;
}
