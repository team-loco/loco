import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentStatusSchema, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { openGroup } from "../fixture";
import { WEST, EAST } from "../settings/settings-fixture";
import { renderResource, resourceFixture } from "./resource-fixture";

function replicasFixture({ fresh = false, count = 2 } = {}) {
	const fixture = resourceFixture([WEST, EAST]);
	const now = Date.now();
	const regions = fixture.state.deployments.map((deployment, regionIndex) => {
		deployment.createdAt = timestampFromMs(now - (fresh ? 30_000 : 3600_000));
		const placement = deployment.placements[0]!;
		placement.startedAt = deployment.createdAt;
		placement.status = PlacementStatus.RUNNING;
		placement.desiredReplicas = count;
		const { spec: oneof } = deployment.spec!;
		if (oneof.case !== "service") throw new Error("the fixture deploys a service");
		const spec = oneof.value;
		spec.regions[placement.region] = {
			...spec.regions[placement.region]!,
			cpu: "500m",
			memory: "256Mi",
		};
		const suffixes = regionIndex === 0 ? ["a1", "b2"] : ["c3", "d4"];
		return {
			region: placement.region,
			deploymentId: deployment.id,
			status: ResourceStatus.HEALTHY,
			replicas: Array.from({ length: count }, (_, index) => ({
				uid: `${placement.region}-${index}`,
				name: `resource-${fixture.state.resource.id}-7c9f8d6b5-${suffixes[index] ?? `p${String(index)}`}`,
				deploymentId: deployment.id,
				ready: index === 0,
				state: index === 0 ? "Serving" : "Failing",
				restarts: index === 0 ? 0 : 4,
				startedAt: timestampFromMs(now - (fresh ? 20_000 : 3 * 3600_000)),
			})),
		};
	});
	fixture.state.resource.environmentStatuses = [
		create(EnvironmentStatusSchema, { environmentId: "env-1", status: ResourceStatus.HEALTHY, regions }),
	];
	fixture.api.on(ObservabilityService, {
		queryMetrics: (request) => {
			if (!request.byPod) {
				return {
					series: [{ resourceId: "res-1", points: [{ timestamp: timestampFromMs(now - 60_000), value: 0.42 }] }],
				};
			}
			const values = request.params!.metricName.includes("cpu") ? [0.45, 0.9] : [0.6, 0.99];
			const series = regions.flatMap((region) => {
				if (region.region !== request.params!.region) return [];
				const sampleCount = region.region === WEST ? 2 : 1;
				return region.replicas.slice(0, sampleCount).map((replica, index) => ({
					resourceId: "res-1",
					labels: { "loco.replica": replica.name.slice(`resource-${fixture.state.resource.id}-`.length) },
					points: [{ timestamp: timestampFromMs(now - 30_000), value: values[index]! }],
				}));
			});
			return { series };
		},
	});
	return fixture;
}
const panel = () => page.getByRole("region", { name: "Metrics", exact: true });
const cells = (region: string) => page.getByRole("group", { name: `Replicas in ${region}`, exact: true });
const popover = () => page.getByRole("dialog");
async function overview(fixture = replicasFixture()) {
	const rendered = await renderResource(fixture);
	await expect.element(panel()).toBeVisible();
	await expect.poll(() => rendered.queryClient.isFetching()).toBe(0);
	return fixture;
}

test("replica popovers show identity, state, restarts and usage, close and link to that replica's logs", async () => {
	const { api } = await overview();
	await cells(WEST).getByRole("button", { name: /^a1, / }).click();
	await expect.element(popover()).toMatchTextContent("a1");
	await expect.element(popover()).toMatchTextContent("Serving");
	await expect.element(popover()).toMatchTextContent("CPU 0.23/0.5 vCPU");
	await expect.element(popover()).toMatchTextContent("Mem 154/256 Mi");
	const href = popover().getByRole("link", { name: "Replica logs", exact: true }).element().getAttribute("href")!;
	expect(new URL(href, location.origin).searchParams.get("q")).toBe("replica:7c9f8d6b5-a1");
	await popover().getByRole("button", { name: "Close", exact: true }).click();
	await expect.element(popover()).not.toBeInTheDocument();
	await cells(WEST).getByRole("button", { name: /^b2, / }).click();
	await expect.element(popover()).toMatchTextContent("Failing, 4 restarts");
	await expect.element(popover()).toMatchTextContent("CPU 0.45/0.5 vCPU");
	await userEvent.keyboard("{Escape}");
	await expect.element(popover()).not.toBeInTheDocument();
	await cells(EAST).getByRole("button", { name: /^d4, / }).click();
	await expect.element(popover()).toMatchTextContent("CPU —");
	await expect.element(popover()).toMatchTextContent("Mem —");
	await userEvent.keyboard("{Escape}");
	await expect.element(popover()).not.toBeInTheDocument();
	for (const region of [WEST, EAST])
		for (const metricName of ["k8s.pod.cpu.limit.utilization", "k8s.pod.memory.limit.utilization"]) {
			const sent = api
				.requests(ObservabilityService, "queryMetrics")
				.map((request) => ({ ...request.scope, ...request.params, byPod: request.byPod }));
			expect(sent).toEqual(
				expect.arrayContaining([expect.objectContaining({ region, resourceIds: ["res-1"], metricName, byPod: true })]),
			);
		}
});

test("replica usage that could not be read says Unavailable, not a dash", async () => {
	const fixture = replicasFixture();
	fixture.api.on(ObservabilityService, {
		queryMetrics: (request) => {
			if (request.byPod) throw new ConnectError("metrics store is down", Code.Internal);
			return { series: [] };
		},
	});
	await overview(fixture);
	await cells(WEST).getByRole("button", { name: /^a1, / }).click();
	await expect.element(popover()).toMatchTextContent("CPU Unavailable");
	await expect.element(popover()).toMatchTextContent("Mem Unavailable");
});

test("many replica controls coexist with average charts and remain reachable on a phone without page overflow", async () => {
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	await overview(replicasFixture({ count: 13 }));
	for (const region of [WEST, EAST]) await expect.element(cells(region).getByRole("button")).toHaveLength(13);
	await expect.element(panel().getByLabelText("CPU: average per region", { exact: true })).toBeVisible();
	await expect.element(panel().getByLabelText("Memory: average per region", { exact: true })).toBeVisible();
	await expect.element(panel().getByText("average per region", { exact: true })).toHaveLength(2);
	await expect.element(panel().getByText("Per-replica status", { exact: false })).not.toBeInTheDocument();
	for (const region of [WEST, EAST]) {
		const last = cells(region).getByRole("button").last();
		await last.click();
		await expect.element(popover()).toBeVisible();
		await userEvent.keyboard("{Escape}");
	}
	expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
});

test("a single autoscaled region keeps every reported cell beside charts labelled average", async () => {
	const fixture = replicasFixture({ count: 13 });
	fixture.state.deployments.splice(1);
	fixture.state.resource.environmentStatuses[0]!.regions.splice(1);
	await overview(fixture);
	await expect.element(cells(WEST).getByRole("button")).toHaveLength(13);
	await expect.element(cells(WEST)).not.toMatchTextContent("avg");
	await expect.element(panel().getByLabelText("CPU: average", { exact: true })).toBeVisible();
	await expect.element(panel().getByLabelText("Memory: average", { exact: true })).toBeVisible();
	await expect.element(panel().getByText("average", { exact: true })).toHaveLength(2);
});

test("secret changes after startup offer a restart in overview and settings", async () => {
	const fixture = replicasFixture();
	fixture.api.on(SecretService, {
		listSecrets: () => ({
			secrets: [
				{
					name: "STRIPE_SECRET_KEY",
					version: 2,
					updatedAt: timestampFromMs(Date.now()),
					usedBy: [{ resourceId: "res-1" }],
				},
				{ name: "OTHER_KEY", version: 1, updatedAt: timestampFromMs(Date.now()), usedBy: [{ resourceId: "other" }] },
			],
		}),
	});
	await overview(fixture);
	await expect
		.poll(() => document.querySelector("#secrets-notice-ov")?.textContent)
		.toMatch(/^STRIPE_SECRET_KEY changed after this deployment\. Restart to use the new value\.\s*Restart$/);
	await page.getByRole("button", { name: "Restart", exact: true }).click();
	const restart = page.getByRole("dialog", { name: "Restart Public Shop", exact: true });
	await expect.element(restart).toBeVisible();
	await restart.getByRole("button", { name: "Cancel", exact: true }).click();
	await page.getByRole("button", { name: "Resource settings", exact: true }).click();
	await expect.poll(() => document.querySelector("#secrets-notice-set")?.textContent).toContain("STRIPE_SECRET_KEY");
});

test("secret changes before startup and other resources' changes show no restart notice", async () => {
	const fixture = replicasFixture();
	fixture.api.on(SecretService, {
		listSecrets: () => ({
			secrets: [
				{
					name: "STRIPE_SECRET_KEY",
					version: 2,
					updatedAt: timestampFromMs(Date.now() - 4 * 3600_000),
					usedBy: [{ resourceId: "res-1" }],
				},
				{ name: "OTHER_KEY", version: 1, updatedAt: timestampFromMs(Date.now()), usedBy: [{ resourceId: "other" }] },
			],
		}),
	});
	await overview(fixture);
	// Reopen overview after the answers settle so absence is checked in a new render.
	await page.getByRole("button", { name: "Resource settings", exact: true }).click();
	await openGroup("Network");
	await expect.element(page.getByRole("textbox", { name: "Port", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await expect.element(panel()).toBeVisible();
	await expect.element(cells(WEST).getByRole("button")).toHaveLength(2);
	await expect.poll(() => document.querySelector("#secrets-notice-ov")).toBeNull();
});

test("a fresh resource hides charts and usage until two minutes have passed, then shows the normal no-data state", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	const fixture = replicasFixture({ fresh: true, count: 1 });
	fixture.api.on(ObservabilityService, { queryMetrics: () => ({ series: [] }) });
	await overview(fixture);
	await expect
		.element(panel())
		.toMatchTextContent("CPU and memory show up a couple of minutes after Public Shop first starts.");
	await expect.element(panel().getByText("No data in this range", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Time range", exact: true })).not.toBeInTheDocument();
	await cells(WEST).getByRole("button").click();
	await expect.element(popover()).not.toMatchTextContent("CPU");
	await userEvent.keyboard("{Escape}");
	await vi.advanceTimersByTimeAsync(2 * 60_000);
	await expect.element(panel().getByText("No data in this range", { exact: true })).toHaveLength(2);
	await expect.element(panel()).not.toMatchTextContent("a couple of minutes");
	await cells(WEST).getByRole("button").click();
	await expect.element(popover()).toMatchTextContent("CPU —");
	await expect.element(page.getByRole("group", { name: "Time range", exact: true })).toBeVisible();
});
