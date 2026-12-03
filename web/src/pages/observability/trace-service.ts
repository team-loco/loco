import type { TraceSpan } from "@gen/loco/observability/v1/observability_pb";

const SERVICE_COLORS = 8;
// The worker's collector sets it to the component's name on spans Loco itself writes, such as the gateway's.
const PLATFORM_COMPONENT = "loco.platform.component";

type IdentitySpan = Pick<TraceSpan, "serviceName" | "resourceId"> & Partial<Pick<TraceSpan, "resourceAttributes">>;

// traceIdentity names a span by its Loco resource, keeping a differing OTel service name as secondary;
// a Loco component's span is named by the component.
export function traceIdentity(
	span: IdentitySpan,
	resourceName?: string,
): { name: string; service: string | undefined } {
	const component = span.resourceAttributes?.[PLATFORM_COMPONENT];
	if (component !== undefined) return { name: component, service: undefined };
	if (resourceName === undefined) return { name: span.serviceName || "Unknown service", service: undefined };
	const own =
		span.serviceName === "" || span.serviceName === `resource-${span.resourceId}` || span.serviceName === resourceName;
	return { name: resourceName, service: own ? undefined : span.serviceName };
}

export function traceServiceLabel(span: IdentitySpan, resourceName?: string): string {
	const { name, service } = traceIdentity(span, resourceName);
	return service === undefined ? name : `${name} (${service})`;
}

export function traceServiceKey(span: IdentitySpan): string {
	return span.resourceAttributes?.[PLATFORM_COMPONENT] ?? JSON.stringify([span.resourceId, span.serviceName]);
}

export function traceColors(keys: string[]): Map<string, string> {
	return new Map(
		keys.map((key, rank) => {
			const base = `var(--series-${String(rank % SERVICE_COLORS)})`;
			const cycle = Math.floor(rank / SERVICE_COLORS);
			return [key, cycle === 0 ? base : `color-mix(in oklch, ${base} ${String(100 / (cycle + 1))}%, var(--fg))`];
		}),
	);
}
