import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { desktop, setup } from "../dashboard/dashboard-fixture";
import { API, WEB, box, lines, mapApi, service, showVariables } from "./map-fixture";

const START = Date.parse("2026-12-28T10:00:00Z");
const END = Date.parse("2026-12-28T10:30:00Z");
const DAY_MS = 86_400_000;

const read = (calls: { caller?: string; callee?: string; mostlyFailed?: boolean }[] = []) => ({
	lines: calls.map(({ caller = WEB.id, callee = API.id, mostlyFailed = false }) => ({
		callerResourceId: caller,
		calleeResourceId: callee,
		mostlyFailed,
	})),
	readStartTime: timestampFromMs(START),
	readEndTime: timestampFromMs(END),
});

const PUBLIC_WEB = service("web", ["us-ca-1"]);
PUBLIC_WEB.domains = [{ environmentId: "env-1", domain: "web.example.test" }] as (typeof PUBLIC_WEB)["domains"];

/** The API with `web` public, answering `requests` to it, `errors` of them failed. */
function publicApi(requests: number, errors: number, map = read([{}])) {
	return mapApi("PUBLIC_URL", [PUBLIC_WEB, API]).on(ObservabilityService, {
		queryServiceMap: () => map,
		queryMetrics: ({ params }) => ({
			series: [
				{
					resourceId: PUBLIC_WEB.id,
					points: [
						{
							timestamp: timestampFromMs(START),
							value: params?.metricName === "cluster.upstream_rq_xx" ? errors : requests,
						},
					],
				},
			],
		}),
	});
}

const trafficApi = (map = read([{}])) => mapApi().on(ObservabilityService, { queryServiceMap: () => map });

const showLines = async (name: "Traffic" | "Variables") => {
	await page.getByRole("group", { name: "Lines" }).getByRole("button", { name, exact: true }).click();
};
const line = (name: string) => page.getByRole("button", { name, exact: true });
const marks = () => document.querySelectorAll('[role="region"] [data-mark="failing"]').length;

test("the map opens on the calls seen and names the period read", async () => {
	const api = trafficApi();
	await setup("map", desktop, api);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByText(/^Calls seen from .* to .*\. A call with no line was not seen/)).toBeVisible();
	expect(lines("traffic")).toBe(1);
	expect(lines("reference")).toBe(0);
	expect(marks()).toBe(0);
	const [request] = api.requests(ObservabilityService, "queryServiceMap");
	expect(request!.scope?.environmentId).toBe("env-1");
	expect(request!.scope?.resourceIds).toEqual([API.id, WEB.id]);
	expect(Number(request!.endTime!.seconds - request!.startTime!.seconds)).toBe(DAY_MS / 1000);
	// No resource is public, so there is no Internet and nothing to ask about it.
	await expect.element(page.getByRole("group", { name: "Internet" })).not.toBeInTheDocument();
	expect(api.requests(ObservabilityService, "queryMetrics")).toHaveLength(0);
});

test("a mostly failing line is marked and named, not only coloured", async () => {
	await setup("map", desktop, trafficApi(read([{ mostlyFailed: true }])));
	await expect.element(line("web calls api, most calls failing")).toBeInTheDocument();
	expect(lines("failing")).toBe(1);
	expect(marks()).toBe(1);
	await box("web").click();
	const calls = page.getByRole("region", { name: "Calls", exact: true });
	await expect.element(calls.getByRole("button", { name: "api" })).toBeVisible();
	await expect.element(calls.getByText("Most calls failing")).toBeVisible();
	await expect.element(page.getByRole("region", { name: "Called by" })).toHaveTextContent("None seen");
});

test.each([
	[100, 2, "Internet calls web"],
	[100, 51, "Internet calls web, most calls failing"],
])("%i public requests with %i failed draw the line from the Internet", async (requests, errors, name) => {
	const api = publicApi(requests, errors);
	await setup("map", desktop, api);
	await expect.element(line(name)).toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Internet" })).toBeVisible();
	const asked = api.requests(ObservabilityService, "queryMetrics");
	expect(asked.map((q) => [q.params?.metricName, q.params?.aggregation, q.scope?.resourceIds])).toEqual([
		["cluster.upstream_rq_completed", "increase", [WEB.id]],
		["cluster.upstream_rq_xx", "increase", [WEB.id]],
	]);
	// The requests are counted over the period the traces were read.
	expect(Number(asked[0]!.params!.startTime!.seconds)).toBe(START / 1000);
	expect(Number(asked[0]!.params!.endTime!.seconds)).toBe(END / 1000);
});

test("a public resource with no requests has no line from the Internet", async () => {
	await setup("map", desktop, publicApi(0, 0));
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Internet" })).not.toBeInTheDocument();
});

const places = () =>
	["web", "api"].map((name) => {
		const { x, y } = box(name).element().getBoundingClientRect();
		return [Math.round(x), Math.round(y)];
	});

test("changing the lines moves no box", async () => {
	await setup("map", desktop, publicApi(10, 0));
	await expect.element(page.getByRole("group", { name: "Internet" })).toBeVisible();
	const at = places();
	await showLines("Variables");
	await expect.poll(() => lines("reference")).toBe(1);
	await expect.element(page.getByRole("group", { name: "Internet" })).not.toBeInTheDocument();
	expect(places()).toEqual(at);
	await showLines("Traffic");
	await expect.element(line("web calls api")).toBeInTheDocument();
	expect(places()).toEqual(at);
});

test("too much traffic says so and offers the variables", async () => {
	await setup("map", desktop, mapApi().on(ObservabilityService, { queryServiceMap: () => ({ tooMuchTraffic: true }) }));
	await expect.element(page.getByText("There is too much traffic", { exact: false })).toBeVisible();
	await expect.element(page.getByText("No calls between resources", { exact: false })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Show variables" }).click();
	await expect.poll(() => lines("reference")).toBe(1);
});

test("no calls seen says apps must send traces and offers the variables", async () => {
	await setup("map", desktop, trafficApi(read()));
	await expect
		.element(page.getByText(/^No calls between resources were seen from .*\. .*your apps must send them\.$/))
		.toBeVisible();
	await page.getByRole("button", { name: "Show variables" }).click();
	await expect.poll(() => lines("reference")).toBe(1);
});

test("a failed read of the traffic is an error that can be retried", async () => {
	let fail = true;
	await setup(
		"map",
		desktop,
		mapApi().on(ObservabilityService, {
			queryServiceMap: () => {
				if (fail) throw new ConnectError("clickhouse offline", Code.Internal);
				return read([{}]);
			},
		}),
	);
	const banner = page.getByRole("alert");
	await expect.element(banner.getByText("Couldn’t load the traffic lines")).toBeVisible();
	await expect.element(page.getByText("No calls between resources", { exact: false })).not.toBeInTheDocument();
	await expect.element(box("web")).toBeVisible();
	fail = false;
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(banner).not.toBeInTheDocument();
});

test("someone who reads only the resources sees the calls between them", async () => {
	const api = trafficApi().on(TokenService, {
		getScopes: () => ({
			scopes: [WEB, API].map((r) => ({ entityType: EntityType.RESOURCE, entityId: r.id, scope: Scope.READ })),
		}),
	});
	await setup("map", desktop, api);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByText("Lines need read access", { exact: false })).not.toBeInTheDocument();
});

/** Puts the tab in the background, or brings it back. */
function setTab(state: DocumentVisibilityState) {
	Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
	document.dispatchEvent(new Event("visibilitychange"));
}

test("the traffic is read once a minute, and not in a hidden tab or behind the variables", async () => {
	vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
	onTestFinished(() => {
		vi.useRealTimers();
		Reflect.deleteProperty(document, "visibilityState");
	});
	const api = trafficApi();
	const reads = () => api.requests(ObservabilityService, "queryServiceMap").length;
	await setup("map", desktop, api);
	await expect.element(line("web calls api")).toBeInTheDocument();
	expect(reads()).toBe(1);
	await showLines("Variables");
	await showLines("Traffic");
	await vi.advanceTimersByTimeAsync(30_000);
	expect(reads()).toBe(1);
	await vi.advanceTimersByTimeAsync(31_000);
	await expect.poll(reads).toBe(2);
	setTab("hidden");
	await vi.advanceTimersByTimeAsync(180_000);
	expect(reads()).toBe(2);
	setTab("visible");
	await expect.poll(reads).toBe(3);
	await showLines("Variables");
	await vi.advanceTimersByTimeAsync(180_000);
	expect(reads()).toBe(3);
});

test("the widget shows the calls seen, and its variables on request", async () => {
	const api = trafficApi().on(ResourceService, { listResourceOutputs: () => ({}) });
	await setup("dashboard", desktop, api);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByText("Calls seen from", { exact: false })).toBeVisible();
	await showVariables();
	await expect.element(line("web calls api")).not.toBeInTheDocument();
	await expect.element(page.getByText("Calls seen from", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByRole("link", { name: "Open map" })).toHaveAttribute("href", /lines=variables/);
});
