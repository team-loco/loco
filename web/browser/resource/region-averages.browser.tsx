import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { useQueryClient } from "@tanstack/react-query";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ThemeContext } from "@/lib/theme-context";
import { RegionAverages, useRegionAverages } from "@/pages/resource/RegionAverages";

import { FakeApi, renderApp, staticTheme } from "../fixture";
import { renderResource, resourceFixture } from "./resource-fixture";

const MINUTE = 60_000;

type Props = Omit<Parameters<typeof RegionAverages>[0], "results"> & {
	metricName: string;
	workspaceId: string;
	environmentId: string;
};

function Averages({ metricName, workspaceId, environmentId, ...props }: Props) {
	const results = useRegionAverages({
		metricName,
		workspaceId,
		environmentId,
		regions: props.regions,
		resourceId: props.resourceId,
		range: props.range,
		enabled: true,
	});
	return <RegionAverages {...props} results={results} />;
}

test("the hover dot follows the cursor to the nearest sample when data covers only the end of the window", async () => {
	await page.viewport(1000, 700);
	const now = Date.now();
	const api = new FakeApi().on(ObservabilityService, {
		queryMetrics: () => ({
			series: [
				{
					labels: {},
					points: Array.from({ length: 16 }, (_, i) => ({
						timestamp: timestampFromMs(now - (15 - i) * MINUTE),
						value: 0.01 + i / 1000,
					})),
				},
			],
		}),
	});
	await renderApp(
		<ThemeContext value={staticTheme}>
			<div style={{ width: 900 }}>
				<Averages
					title="CPU"
					metricName="cpu"
					unitsPerValue={1000}
					regions={["local-1"]}
					workspaceId="w"
					environmentId="e"
					resourceId="r"
					range="1h"
					limits={new Map([["local-1", [{ from: now - 30 * MINUTE, limit: 100 }]]])}
					markers={[]}
					format={(v) => `${v.toFixed(1)} m`}
					scale={() => ({ divisor: 1, unit: "m", decimals: 0 })}
				/>
			</div>
		</ThemeContext>,
		{ api },
	);
	await expect.element(page.getByLabelText("CPU: average")).toBeVisible();
	const el = page.getByLabelText("CPU: average").element();
	const plot = el.querySelector(".recharts-cartesian-grid")!.getBoundingClientRect();
	for (const f of [0.8, 0.9, 0.97]) {
		const x = plot.left + plot.width * f;
		await userEvent.hover(el, {
			position: { x: x - el.getBoundingClientRect().left, y: 80 },
		});
		await expect
			.poll(() => {
				const dot = el.querySelector(".recharts-active-dot circle")?.getBoundingClientRect();
				return dot === undefined ? Infinity : Math.abs(dot.left + dot.width / 2 - x);
			})
			.toBeLessThan(plot.width / 120);
	}
});

test("a region whose metrics failed reads Unavailable in the legend while another region's data stays visible", async () => {
	const now = Date.now();
	const api = new FakeApi().on(ObservabilityService, {
		queryMetrics: (request) => {
			if (request.params?.region === "west") throw new ConnectError("west metrics unavailable", Code.Unavailable);
			return {
				series: [
					{
						labels: {},
						points: Array.from({ length: 4 }, (_, i) => ({
							timestamp: timestampFromMs(now - (3 - i) * MINUTE),
							value: 0.5,
						})),
					},
				],
			};
		},
	});
	await renderApp(
		<ThemeContext value={staticTheme}>
			<div style={{ width: 900 }}>
				<Averages
					title="CPU"
					metricName="cpu"
					unitsPerValue={1000}
					regions={["east", "west"]}
					workspaceId="w"
					environmentId="e"
					resourceId="r"
					range="1h"
					limits={new Map()}
					markers={[]}
					format={(v) => `${v.toFixed(1)} m`}
					scale={() => ({ divisor: 1, unit: "m", decimals: 0 })}
				/>
			</div>
		</ThemeContext>,
		{ api },
	);
	await expect.element(page.getByLabelText("CPU: average per region")).toBeVisible();
	await expect.element(page.getByText("Unavailable", { exact: true })).toBeVisible();
	await expect.element(page.getByText("500.0 m").first()).toBeVisible();
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
});

function Refresh() {
	const queryClient = useQueryClient();
	return (
		<button
			type="button"
			onClick={() => {
				void queryClient.invalidateQueries();
			}}
		>
			Refresh
		</button>
	);
}

test("a region whose refresh fails keeps its earlier data on the chart and reads Unavailable", async () => {
	const now = Date.now();
	let westFails = false;
	const api = new FakeApi().on(ObservabilityService, {
		queryMetrics: (request) => {
			if (westFails && request.params?.region === "west") throw new ConnectError("west unavailable", Code.Unavailable);
			return {
				series: [
					{
						labels: {},
						points: Array.from({ length: 4 }, (_, i) => ({
							timestamp: timestampFromMs(now - (3 - i) * MINUTE),
							value: 0.5,
						})),
					},
				],
			};
		},
	});
	await renderApp(
		<ThemeContext value={staticTheme}>
			<Refresh />
			<div style={{ width: 900 }}>
				<Averages
					title="CPU"
					metricName="cpu"
					unitsPerValue={1000}
					regions={["east", "west"]}
					workspaceId="w"
					environmentId="e"
					resourceId="r"
					range="1h"
					limits={new Map()}
					markers={[]}
					format={(v) => `${v.toFixed(1)} m`}
					scale={() => ({ divisor: 1, unit: "m", decimals: 0 })}
				/>
			</div>
		</ThemeContext>,
		{ api },
	);
	await expect.element(page.getByText("500.0 m").first()).toBeVisible();
	await expect.element(page.getByText("Unavailable", { exact: true })).not.toBeInTheDocument();

	westFails = true;
	await page.getByRole("button", { name: "Refresh", exact: true }).click();
	await expect.element(page.getByText("Unavailable", { exact: true })).toBeVisible();
	await expect.element(page.getByLabelText("CPU: average per region")).toBeVisible();
	await expect.element(page.getByText("500.0 m")).toBeVisible();
});

test("the Metrics section shows one banner when both charts fail", async () => {
	const fixture = resourceFixture();
	fixture.api.on(ObservabilityService, {
		queryMetrics: () => {
			throw new ConnectError("metrics store is down", Code.Internal);
		},
	});
	await renderResource(fixture);
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load metrics" });
	await expect.element(banner).toBeVisible();
	await expect.element(banner).toHaveLength(1);
	await expect.element(page.getByText("Failed to load", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByText("No data in this range")).not.toBeInTheDocument();
});

test("the deployments behind the limits and the markers share the Metrics banner", async () => {
	const fixture = resourceFixture();
	fixture.api.on(DeploymentService, {
		queryDeploymentBuckets: () => {
			throw new ConnectError("buckets are down", Code.Internal);
		},
		listDeployments: (request) => {
			if (request.startTime !== undefined) throw new ConnectError("deployments are down", Code.Internal);
			return { deployments: fixture.state.deployments };
		},
	});
	await renderResource(fixture);
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load the deployments that set the limits" });
	await expect.element(banner).toBeVisible();
	await expect.element(banner).toMatchTextContent("the deployments that set the limits and the deployment markers");
	await expect.element(page.getByRole("alert").filter({ hasText: "Couldn’t load" })).toHaveLength(1);
});
