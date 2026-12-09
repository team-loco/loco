import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	type MetricSeries,
	MetricPointSchema,
	MetricSeriesSchema,
	ObservabilityService,
} from "@gen/loco/observability/v1/observability_pb";
import {
	ResourceSchema,
	ResourceService,
	ResourceStatus,
	ResourceType,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";

import { BUCKET_METRICS } from "@/lib/bucket";

import { dashboardApi, desktop, longName, resources, resourcesTable, setup } from "./dashboard-fixture";

const status = (region: string) => [
	{
		environmentId: "env-1",
		status: ResourceStatus.HEALTHY,
		regions: [{ region, desiredReplicas: 1, readyReplicas: 1 }],
	},
];

const job = create(ResourceSchema, {
	id: "job-1",
	workspaceId: "wks-1",
	slug: "nightly-report",
	name: "nightly-report",
	type: ResourceType.JOB,
	environments: [
		{
			environmentId: "env-1",
			spec: { spec: { case: "job", value: { schedule: "0 3 * * *", timeZone: "UTC" } } },
		},
	],
	environmentStatuses: status("us-ca-1"),
});

const bucketResource = (id: string, name: string, domain: string) =>
	create(ResourceSchema, {
		id,
		workspaceId: "wks-1",
		slug: name,
		name,
		description: "Files people upload",
		type: ResourceType.BUCKET,
		domains: domain === "" ? [] : [{ domain, environmentId: "env-1" }],
		environments: [{ environmentId: "env-1", spec: { spec: { case: "bucket", value: { region: "us-east-1" } } } }],
		environmentStatuses: status("us-east-1"),
	});
const bucket = bucketResource("bkt-1", "uploads", "uploads.onloco.app");

const everything = [...resources, job, bucket];

function series(id: string, values: number[], labels: Record<string, string> = {}) {
	const now = Math.floor(Date.now() / 60_000) * 60_000;
	return create(MetricSeriesSchema, {
		resourceId: id,
		labels,
		points: values.map((value, i) =>
			create(MetricPointSchema, { timestamp: timestampFromMs(now - (values.length - i) * 60_000), value }),
		),
	});
}

const usage: Record<string, MetricSeries[]> = {
	[BUCKET_METRICS.sizeBytes]: [series("bkt-1", [13_000_000_000, 13_300_000_000])],
	[BUCKET_METRICS.objects]: [series("bkt-1", [48_000, 48_210])],
	[BUCKET_METRICS.requests]: [
		series("bkt-1", [10, 25, 40], { outcome: "2xx" }),
		series("bkt-1", [2, 5, 5], { outcome: "5xx" }),
	],
};

function groupsApi(all: Resource[] = everything) {
	return dashboardApi()
		.on(ResourceService, {
			listWorkspaceResources: (request) => {
				const matching = all.filter((r) => request.type === ResourceType.UNSPECIFIED || r.type === request.type);
				const types = [ResourceType.SERVICE, ResourceType.JOB, ResourceType.BUCKET].map((type) => ({
					type,
					count: all.filter((r) => r.type === type).length,
				}));
				return {
					resources: request.pageSize === 1 ? matching.slice(0, 1) : matching,
					totalCount: matching.length,
					facets: request.includeFacets ? { types } : undefined,
				};
			},
			queryJobActivity: () => ({}),
		})
		.on(ObservabilityService, {
			queryMetrics: (request) => ({ series: usage[request.params?.metricName ?? ""] ?? [] }),
			queryRequestMetrics: () => ({
				buckets: [
					{ timestamp: timestampFromMs(Date.now() - 600_000), ttfbP95Millis: 80 },
					{ timestamp: timestampFromMs(Date.now() - 300_000), ttfbP95Millis: 63 },
					{ timestamp: timestampFromMs(Date.now()), ttfbP95Millis: Number.NaN },
				],
			}),
		});
}

test("the dashboard groups services, jobs and buckets with their counts and lists each job once", async () => {
	await setup("dashboard", desktop, groupsApi());
	const headings = page.getByRole("region", { name: "Resources", exact: true }).getByRole("heading", { level: 3 });
	await expect.element(headings.nth(0)).toMatchTextContent(/^Services\s*2$/);
	await expect.element(headings.nth(1)).toMatchTextContent(/^Jobs\s*1$/);
	await expect.element(headings.nth(2)).toMatchTextContent(/^Buckets\s*1$/);
	const shown = page.getByRole("region", { name: "Resources", exact: true }).getByText(job.name, { exact: true });
	await expect.element(shown).toBeVisible();
	expect(shown.elements()).toHaveLength(1);
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true })).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).not.toHaveTextContent(job.name);
});

test("a group with no row on the page is left out", async () => {
	await setup("dashboard", desktop, groupsApi(resources));
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services/ })).toBeVisible();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Jobs/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Buckets/ })).not.toBeInTheDocument();
});

test("a bucket row shows its status, region, request rate, size, objects and latency", async () => {
	await setup("dashboard", desktop, groupsApi());
	const table = page.getByRole("table", { name: "Buckets", exact: true });
	const row = table.getByRole("row").filter({ hasText: "uploads" });
	await expect.element(row.getByText("Healthy", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Files people upload", { exact: true })).toBeVisible();
	await expect.element(row.getByText("us-east-1", { exact: true })).toBeVisible();
	await expect.element(row.getByText("13.3 GB", { exact: true })).toBeVisible();
	await expect.element(row.getByText("48,210 objects", { exact: true })).toBeVisible();
	await expect.element(row.getByText("45/s", { exact: true })).toBeVisible();
	await expect.element(row.getByText("63ms", { exact: true })).toBeVisible();
});

test("the bucket row reads the newest gauges, requests by outcome and the gateway's time to first byte", async () => {
	const { api } = await setup("dashboard", desktop, groupsApi());
	await expect.element(page.getByText("45/s", { exact: true })).toBeVisible();
	const params = api.requests(ObservabilityService, "queryMetrics").map((request) => request.params!);
	const sent = (metricName: string) => params.find((p) => p.metricName === metricName);
	expect(sent(BUCKET_METRICS.sizeBytes)).toMatchObject({ aggregation: "last" });
	expect(sent(BUCKET_METRICS.objects)).toMatchObject({ aggregation: "last" });
	expect(sent(BUCKET_METRICS.requests)).toMatchObject({ aggregation: "rate", groupByAttribute: "outcome" });
	expect(api.requests(ObservabilityService, "queryRequestMetrics")).toMatchObject([
		{ resourceId: "bkt-1", combinePaths: true },
	]);
});

test("a bucket without metrics shows dashes", async () => {
	const api = groupsApi().on(ObservabilityService, {
		queryMetrics: () => ({ series: [] }),
		queryRequestMetrics: () => ({ buckets: [] }),
	});
	await setup("dashboard", desktop, api);
	const row = page.getByRole("table", { name: "Buckets", exact: true }).getByRole("row").filter({ hasText: "uploads" });
	await expect.element(row.getByText("—", { exact: true }).first()).toBeVisible();
	await expect.element(row.getByText("13.3 GB")).not.toBeInTheDocument();
});

test("the bucket row menu browses, copies the endpoint and opens settings", async () => {
	const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	try {
		const { router } = await setup("dashboard", desktop, groupsApi());
		const open = async () => {
			await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
		};
		await open();
		const menu = page.getByRole("menu");
		for (const name of ["Browse objects", "Copy S3 endpoint", "Settings", "Delete"])
			await expect.element(menu.getByRole("menuitem", { name, exact: true })).toBeVisible();
		await menu.getByRole("menuitem", { name: "Copy S3 endpoint", exact: true }).click();
		expect(write).toHaveBeenCalledWith("https://uploads.onloco.app");
		await expect.element(page.getByText("Copied https://uploads.onloco.app")).toBeVisible();
		await open();
		await page.getByRole("menuitem", { name: "Settings", exact: true }).click();
		expect(router.state.location.pathname).toMatch(/\/resource\/bkt-1$/);
		expect(new URLSearchParams(router.state.location.search).get("tab")).toBe("settings");
	} finally {
		write.mockRestore();
	}
});

test("a bucket without an address offers no endpoint to copy", async () => {
	await setup("dashboard", desktop, groupsApi([bucketResource("bkt-1", "uploads", "")]));
	await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Browse objects", exact: true })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: "Copy S3 endpoint", exact: true })).not.toBeInTheDocument();
});

test("deleting a bucket from its row asks for the name and says what goes", async () => {
	const { api } = await setup("dashboard", desktop, groupsApi().on(ResourceService, { deleteResource: () => ({}) }));
	await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toMatchTextContent(/Deletes the bucket and its objects\./);
	const confirm = dialog.getByRole("button", { name: "Delete", exact: true });
	await expect.element(confirm).toBeDisabled();
	await dialog.getByRole("textbox").fill("uploads");
	await confirm.click();
	await expect.poll(() => api.requests(ResourceService, "deleteResource")).toMatchObject([{ resourceId: "bkt-1" }]);
});

test("filtering by type Bucket lists only buckets", async () => {
	const { api } = await setup("dashboard", desktop, groupsApi());
	await page.getByRole("button", { name: /^Type/ }).click();
	await page.getByRole("menuitemradio", { name: /^Bucket/ }).click();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Buckets/ })).toBeVisible();
	expect(api.requests(ResourceService, "listWorkspaceResources").some((r) => r.type === ResourceType.BUCKET)).toBe(
		true,
	);
});

test("the resources page tags a bucket and shows its size, objects and region in the environment cell", async () => {
	await setup("resources", desktop, groupsApi());
	const row = resourcesTable().getByRole("row").filter({ hasText: "uploads" });
	await expect.element(row.getByText("Bucket", { exact: true })).toBeVisible();
	await expect.element(row.getByText("13.3 GB", { exact: true })).toBeVisible();
	await expect.element(row.getByText("48,210 objects, us-east-1", { exact: true })).toBeVisible();
	await expect.element(resourcesTable().getByRole("row").filter({ hasText: longName })).toBeVisible();
});
