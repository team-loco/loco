import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { useQueryClient } from "@tanstack/react-query";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ThemeContext } from "@/lib/theme-context";
import { RegionAverages } from "@/pages/resource/RegionAverages";

import { FakeApi, renderApp, staticTheme } from "../fixture";

const MINUTE = 60_000;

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
				<RegionAverages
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

test("a region whose metrics failed shows its failure while another region's data stays visible", async () => {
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
				<RegionAverages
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
	await expect.element(page.getByText("Couldn’t load metrics for west")).toBeVisible();
	await expect.element(page.getByText("Failed to load", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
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

test("a region whose refresh fails keeps its earlier data on the chart and is marked failed", async () => {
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
				<RegionAverages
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
	await expect.element(page.getByText("Failed to load", { exact: true })).not.toBeInTheDocument();

	westFails = true;
	await page.getByRole("button", { name: "Refresh", exact: true }).click();
	await expect.element(page.getByText("Couldn’t load metrics for west")).toBeVisible();
	await expect.element(page.getByText("Failed to load", { exact: true })).toBeVisible();
	await expect.element(page.getByLabelText("CPU: average per region")).toBeVisible();
	await expect.element(page.getByText("500.0 m")).toBeVisible();
});
