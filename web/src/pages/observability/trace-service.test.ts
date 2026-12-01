import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { TraceSpanSchema } from "@gen/loco/observability/v1/observability_pb";
import { traceColors, traceIdentity, traceResourceKey, traceServiceLabel } from "./trace-service";

test("resolves only Loco's default service identity to the known workspace resource name", () => {
	const span = create(TraceSpanSchema, {
		resourceId: "id",
		serviceName: "resource-id",
	});
	expect(traceServiceLabel(span, "cart")).toBe("cart");
	expect(traceServiceLabel(span)).toBe("resource-id");
});

test("names a span by its Loco resource and keeps a differing OTel service name as secondary", () => {
	const span = create(TraceSpanSchema, {
		resourceId: "id",
		serviceName: "payments-worker",
	});
	expect(traceIdentity(span, "cart")).toEqual({ name: "cart", service: "payments-worker" });
	expect(traceServiceLabel(span, "cart")).toBe("cart (payments-worker)");
	expect(
		traceIdentity(create(TraceSpanSchema, { resourceId: "id", serviceName: "cart" }), "cart").service,
	).toBeUndefined();
	expect(traceServiceLabel(span)).toBe("payments-worker");
});

test("trace colours stay distinct beyond the chart palette and follow ranked order", () => {
	const keys = Array.from({ length: 24 }, (_, index) => `resource-${String(index)}`);
	const colors = traceColors(keys);
	expect(new Set(colors.values()).size).toBe(keys.length);
	expect(colors.get(keys[0] ?? "")).toBe("var(--series-0)");
	expect([...traceColors(keys).values()]).toEqual([...colors.values()]);
	expect(traceResourceKey({ resourceId: "first", serviceName: "api" })).not.toBe(
		traceResourceKey({ resourceId: "second", serviceName: "api" }),
	);
});

test("gives a Loco component's spans their own identity, apart from the resource they route to", () => {
	const app = create(TraceSpanSchema, { resourceId: "id", serviceName: "cart" });
	const gateway = create(TraceSpanSchema, {
		resourceId: "id",
		serviceName: "loco-gateway",
		resourceAttributes: { "loco.platform.component": "loco-gateway" },
	});
	expect(traceIdentity(gateway, "cart")).toEqual({ name: "loco-gateway", service: undefined });
	expect(traceServiceLabel(gateway, "cart")).toBe("loco-gateway");
	expect(traceResourceKey(gateway)).not.toBe(traceResourceKey(app));
});
