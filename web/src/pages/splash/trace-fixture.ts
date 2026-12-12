import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	LogEntrySchema,
	LogLevel,
	TraceSpanSchema,
	type LogEntry,
	type TraceSpan,
} from "@gen/loco/observability/v1/observability_pb";

import { summarizeTraces, type TraceSummary } from "@/pages/observability/traces";

const TRACE_ID = "4bf92f3577b34da6a3ce929d0e0e4736";
const GATEWAY = "loco-gateway";

/** Span id, parent id, service, name, kind, start offset in ms, duration in ms. */
const SPANS: readonly (readonly [string, string, string, string, string, number, number])[] = [
	["01", "", GATEWAY, "GET /products", "Server", 0, 84.2],
	["02", "01", "web", "GET /products", "Server", 1.4, 81.6],
	["03", "02", "web", "render products page", "Internal", 3.1, 76.3],
	["04", "03", "api", "ProductService/ListProducts", "Client", 6.2, 52.4],
	["05", "04", "api", "ProductService/ListProducts", "Server", 8.1, 49.7],
	["06", "05", "api", "cache lookup", "Internal", 9.4, 3.2],
	["07", "05", "postgres", "SELECT products", "Client", 14.6, 31.8],
	["08", "05", "api", "encode response", "Internal", 47.2, 8.9],
	["09", "03", "api", "PriceService/GetPrices", "Client", 60.8, 14.1],
	["0a", "09", "api", "PriceService/GetPrices", "Server", 62.2, 11.6],
	["0b", "0a", "postgres", "SELECT prices", "Client", 63.5, 8.4],
	["0c", "03", "web", "render HTML", "Internal", 76.4, 3.0],
];

const LOGS: readonly (readonly [number, string, string, LogLevel])[] = [
	[1.8, "GET /products", "02", LogLevel.INFO],
	[9.9, "cache miss for products", "06", LogLevel.INFO],
	[46.6, "loaded 24 products", "07", LogLevel.INFO],
	[75.9, "fetched prices for 24 products", "0a", LogLevel.INFO],
	[79.8, "rendered /products", "0c", LogLevel.INFO],
];

function attributesOf(service: string, name: string): Record<string, string> {
	if (service === "postgres") return { "db.system": "postgresql", "db.operation": "SELECT" };
	if (name.includes("/") && !name.startsWith("GET")) {
		return { "rpc.system": "grpc", "rpc.service": name.split("/")[0] ?? "" };
	}
	if (name.startsWith("GET")) {
		return { "http.request.method": "GET", "http.route": "/products", "http.response.status_code": "200" };
	}
	return {};
}

const spanId = (id: string) => id.padStart(16, "0");

/** A finished request through the gateway, a web app, an API and a database, as the trace viewer receives it. */
export function demoTrace(now: number): { trace: TraceSummary; logs: LogEntry[] } {
	const base = now - 4 * 60_000;
	const stamp = (offset: number) => {
		const timestamp = timestampFromMs(base + Math.floor(offset));
		timestamp.nanos += Math.round((offset - Math.floor(offset)) * 1_000_000);
		return timestamp;
	};
	const spans: TraceSpan[] = SPANS.map(([id, parent, service, name, kind, offset, duration]) =>
		create(TraceSpanSchema, {
			traceId: TRACE_ID,
			spanId: spanId(id),
			parentSpanId: parent === "" ? "" : spanId(parent),
			serviceName: service,
			name,
			kind,
			startTime: stamp(offset),
			durationNanos: BigInt(Math.round(duration * 1_000_000)),
			statusCode: "Ok",
			spanAttributes: attributesOf(service, name),
			resourceAttributes:
				service === GATEWAY
					? { "service.name": service, "loco.platform.component": service }
					: { "service.name": service, "loco.region": "us-ca-1" },
		}),
	);
	const logs = LOGS.map(([offset, body, id, level]) =>
		create(LogEntrySchema, { timestamp: stamp(offset), body, level, traceId: TRACE_ID, spanId: spanId(id) }),
	);
	const [trace] = summarizeTraces(spans);
	if (trace === undefined) throw new Error("The demo trace has no spans");
	return { trace, logs };
}
