import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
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
	VolumeStateSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { BUCKET_METRICS } from "@/lib/bucket";
import { draftsKey } from "@/lib/drafts";

import { dashboardApi, desktop, longName, resources, setup } from "./dashboard-fixture";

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
		domains:
			domain === ""
				? []
				: [
						{
							domain,
							environmentId: "env-1",
							bucketAddress: { endpoint: `https://${domain}`, url: `https://${domain}/${name}-3fa1` },
						},
					],
		environments: [{ environmentId: "env-1", spec: { spec: { case: "bucket", value: { region: "us-east-1" } } } }],
		environmentStatuses: status("us-east-1"),
	});
const S3_HOST = "s3-us-east-1.onloco.app";
const bucket = bucketResource("bkt-1", "uploads", S3_HOST);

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
};

function groupsApi(all: Resource[] = everything) {
	return dashboardApi()
		.on(ResourceService, {
			listWorkspaceResources: (request) => {
				const matching = all.filter((r) => request.type === ResourceType.UNSPECIFIED || r.type === request.type);
				const types = [ResourceType.SERVICE, ResourceType.JOB, ResourceType.BUCKET, ResourceType.VOLUME].map(
					(type) => ({
						type,
						count: all.filter((r) => r.type === type).length,
					}),
				);
				const start = request.pageToken === "" ? 0 : Number(request.pageToken);
				const end = start + request.pageSize;
				return {
					resources: matching.slice(start, end),
					nextPageToken: end < matching.length ? String(end) : "",
					totalCount: matching.length,
					facets: request.includeFacets ? { types } : undefined,
				};
			},
			queryJobActivity: () => ({}),
		})
		.on(ObservabilityService, {
			queryMetrics: (request) => ({ series: usage[request.params?.metricName ?? ""] ?? [] }),
			queryRequestMetrics: (request) => {
				const stepMs = request.intervalSeconds * 1000;
				const ago = (steps: number) => timestampFromMs(Math.floor(Date.now() / stepMs) * stepMs - steps * stepMs);
				return {
					buckets: [
						{
							resourceId: "bkt-1",
							timestamp: ago(2),
							requests: BigInt(10 * request.intervalSeconds),
							ttfbP95Millis: 80,
						},
						{
							resourceId: "bkt-1",
							timestamp: ago(1),
							requests: BigInt(45 * request.intervalSeconds),
							ttfbP95Millis: 63,
						},
						{
							resourceId: "bkt-1",
							timestamp: ago(0),
							requests: BigInt(45 * request.intervalSeconds),
							ttfbP95Millis: Number.NaN,
						},
					],
				};
			},
		});
}

const manyServices = Array.from({ length: 30 }, (_, i) =>
	create(ResourceSchema, {
		id: `svc-${String(i)}`,
		workspaceId: "wks-1",
		slug: `service-${String(i)}`,
		name: `service-${String(i).padStart(2, "0")}`,
		type: ResourceType.SERVICE,
		environmentStatuses: status("us-ca-1"),
	}),
);

test("each group lists its own page of its own type and takes its count from that query", async () => {
	const { api } = await setup("resources", desktop, groupsApi());
	const headings = page.getByRole("heading", { level: 3 });
	await expect.element(headings.nth(0)).toMatchTextContent(/^Services\s*2$/);
	await expect.element(headings.nth(1)).toMatchTextContent(/^Jobs\s*1$/);
	await expect.element(headings.nth(2)).toMatchTextContent(/^Buckets\s*1$/);
	const listed = api.requests(ResourceService, "listWorkspaceResources");
	const groupRequest = (type: ResourceType) => listed.filter((r) => r.type === type && r.includeTotalCount);
	expect(groupRequest(ResourceType.SERVICE)).toMatchObject([{ pageSize: 25, includeTotalCount: true }]);
	expect(groupRequest(ResourceType.JOB)).toMatchObject([{ pageSize: 10, includeTotalCount: true }]);
	expect(groupRequest(ResourceType.BUCKET)).toMatchObject([{ pageSize: 10, includeTotalCount: true }]);
	expect(listed.filter((r) => r.type !== ResourceType.UNSPECIFIED && r.pageSize === 1)).toEqual([]);
	const shown = page.getByRole("main").getByText(job.name, { exact: true });
	await expect.element(shown).toBeVisible();
	expect(shown.elements()).toHaveLength(1);
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true })).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).not.toHaveTextContent(job.name);
});

test("a job and a bucket show when more services exist than one page holds", async () => {
	await setup("resources", desktop, groupsApi([...manyServices, job, bucket]));
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services\s*30$/ })).toBeVisible();
	const serviceRows = page.getByRole("table", { name: "Services", exact: true }).getByRole("row");
	await expect.poll(() => serviceRows.elements().length).toBe(26);
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true }).getByText(job.name)).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Buckets", exact: true }).getByText("uploads")).toBeVisible();
});

test.each([
	["View all services", "service"],
	["View all jobs", "job"],
	["View all buckets", "bucket"],
] as const)("%s narrows the page to that type, keeping the search and sort", async (name, type) => {
	const { router } = await setup("resources", desktop, groupsApi(), "?env=production&q=a&sort=created.desc");
	await page.getByRole("button", { name, exact: true }).click();
	await expect
		.poll(() => Object.fromEntries(new URLSearchParams(router.state.location.search)))
		.toEqual({ env: "production", q: "a", sort: "created.desc", type });
	await expect.element(page.getByRole("button", { name, exact: true })).not.toBeInTheDocument();
});

test("a group with no rows for the filters is left out", async () => {
	await setup("resources", desktop, groupsApi(resources));
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services/ })).toBeVisible();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Jobs/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Buckets/ })).not.toBeInTheDocument();
});

test("a bucket row shows its status, region, request rate, size and objects, and latency once added", async () => {
	await setup("resources", desktop, groupsApi());
	const table = page.getByRole("table", { name: "Buckets", exact: true });
	const row = table.getByRole("row").filter({ hasText: "uploads" });
	await expect.element(row.getByText("Healthy", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Files people upload", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Bucket", { exact: true })).not.toBeInTheDocument();
	await expect.element(row.getByText("us-east-1", { exact: true })).toBeVisible();
	await expect.element(row.getByText("12.4 GiB", { exact: true })).toBeVisible();
	await expect.element(row.getByText("48,210 objects", { exact: true })).toBeVisible();
	await expect.element(row.getByText("45/s", { exact: true })).toBeVisible();
	await expect.element(row.getByText("63ms", { exact: true })).not.toBeInTheDocument();
	await table.getByRole("button", { name: "Add a column", exact: true }).click();
	await page.getByRole("option", { name: "Latency, p95", exact: true }).click();
	await expect.element(row.getByText("63ms", { exact: true })).toBeInTheDocument();
});

test("the bucket row reads the usage gauges with max and the request metrics in one call", async () => {
	const { api } = await setup("resources", desktop, groupsApi());
	await expect.element(page.getByText("45/s", { exact: true })).toBeVisible();
	const params = api.requests(ObservabilityService, "queryMetrics").map((request) => request.params!);
	const sent = (metricName: string) => params.find((p) => p.metricName === metricName);
	expect(sent(BUCKET_METRICS.sizeBytes)).toMatchObject({ aggregation: "max" });
	expect(sent(BUCKET_METRICS.objects)).toMatchObject({ aggregation: "max" });
	const bucketMetrics = params.filter((p) => p.metricName.startsWith("rustfs_"));
	expect(bucketMetrics.every((p) => p.aggregation === "max")).toBe(true);
	expect([...new Set(bucketMetrics.map((p) => p.metricName))].toSorted()).toEqual(
		[BUCKET_METRICS.objects, BUCKET_METRICS.sizeBytes].toSorted(),
	);
	expect(api.requests(ObservabilityService, "queryRequestMetrics")).toMatchObject([
		{ resourceIds: ["bkt-1"], combinePaths: true },
	]);
});

test("the gateway time to first byte of every bucket on the page comes from one request", async () => {
	const second = bucketResource("bkt-2", "backups", "backups.onloco.app");
	const { api } = await setup("resources", desktop, groupsApi([...everything, second]));
	await expect.element(page.getByText("backups", { exact: true })).toBeVisible();
	await expect.poll(() => api.requests(ObservabilityService, "queryRequestMetrics")).toHaveLength(1);
	expect(api.requests(ObservabilityService, "queryRequestMetrics")[0]!.resourceIds.toSorted()).toEqual([
		"bkt-1",
		"bkt-2",
	]);
});

test("a bucket without metrics shows dashes", async () => {
	const api = groupsApi().on(ObservabilityService, {
		queryMetrics: () => ({ series: [] }),
		queryRequestMetrics: () => ({ buckets: [] }),
	});
	await setup("resources", desktop, api);
	const row = page.getByRole("table", { name: "Buckets", exact: true }).getByRole("row").filter({ hasText: "uploads" });
	await expect.element(row.getByText("—", { exact: true })).toHaveLength(1);
	await expect.element(row.getByText("<1/min", { exact: true })).toBeVisible();
	await expect.element(row.getByText("12.4 GiB")).not.toBeInTheDocument();
});

test("bucket usage that fails to load reads Unavailable instead of a dash", async () => {
	const api = groupsApi().on(ObservabilityService, {
		queryMetrics: () => {
			throw new ConnectError("metrics unavailable", Code.Internal);
		},
		queryRequestMetrics: () => {
			throw new ConnectError("metrics unavailable", Code.Internal);
		},
	});
	await setup("resources", desktop, api);
	const row = page.getByRole("table", { name: "Buckets", exact: true }).getByRole("row").filter({ hasText: "uploads" });
	await expect.poll(() => row.getByText("Unavailable", { exact: true }).elements()).toHaveLength(2);
	expect(row.getByText("—", { exact: true }).elements()).toHaveLength(0);
});

test("the bucket row menu browses, copies the address and the endpoint and opens settings", async () => {
	const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	try {
		const { router } = await setup("resources", desktop, groupsApi());
		const open = async () => {
			await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
		};
		await open();
		const menu = page.getByRole("menu");
		for (const name of ["Browse objects", "Copy bucket address", "Copy S3 endpoint", "Settings", "Delete"])
			await expect.element(menu.getByRole("menuitem", { name, exact: true })).toBeVisible();
		await menu.getByRole("menuitem", { name: "Copy bucket address", exact: true }).click();
		expect(write).toHaveBeenLastCalledWith(`https://${S3_HOST}/uploads-3fa1`);
		await expect.element(page.getByText(`Copied https://${S3_HOST}/uploads-3fa1`)).toBeVisible();
		await open();
		await page.getByRole("menuitem", { name: "Copy S3 endpoint", exact: true }).click();
		expect(write).toHaveBeenLastCalledWith(`https://${S3_HOST}`);
		await open();
		await page.getByRole("menuitem", { name: "Settings", exact: true }).click();
		expect(router.state.location.pathname).toMatch(/\/resource\/bkt-1$/);
		expect(new URLSearchParams(router.state.location.search).get("tab")).toBe("settings");
	} finally {
		write.mockRestore();
	}
});

test("a bucket without an address has nothing to copy", async () => {
	await setup("resources", desktop, groupsApi([bucketResource("bkt-1", "uploads", "")]));
	await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Browse objects", exact: true })).toBeVisible();
	for (const name of ["Copy S3 endpoint", "Copy bucket address"])
		await expect.element(page.getByRole("menuitem", { name, exact: true })).toHaveAttribute("aria-disabled", "true");
});

test("deleting a bucket from its row asks for the name and says what goes", async () => {
	const { api } = await setup("resources", desktop, groupsApi().on(ResourceService, { deleteResource: () => ({}) }));
	await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toMatchTextContent(/Deletes the bucket and its objects in every environment\./);
	const confirm = dialog.getByRole("button", { name: "Delete", exact: true });
	await expect.element(confirm).toBeDisabled();
	await dialog.getByRole("textbox").fill("uploads");
	await confirm.click();
	await expect.poll(() => api.requests(ResourceService, "deleteResource")).toMatchObject([{ resourceId: "bkt-1" }]);
});

const volume = (usedBy = false) =>
	create(ResourceSchema, {
		id: "vol-1",
		workspaceId: "wks-1",
		slug: "pgdata",
		name: "pgdata",
		type: ResourceType.VOLUME,
		environments: [
			{
				environmentId: "env-1",
				spec: { spec: { case: "volume", value: { region: "us-east-1", sizeGib: 10 } } },
				volume: usedBy ? { usedBy: { resourceId: "svc-1", resourceName: "api" } } : {},
			},
		],
	});

test("a volume's row offers no service actions and deletes it through the volume's own dialog", async () => {
	const { api } = await setup(
		"resources",
		desktop,
		groupsApi([volume()]).on(ResourceService, { deleteVolume: () => ({}) }),
	);
	await page.getByRole("button", { name: "Actions for pgdata", exact: true }).click();
	const items = page.getByRole("menu").getByRole("menuitem");
	await expect.element(items).toHaveLength(1);
	await page.getByRole("menuitem", { name: "Delete volume", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await dialog.getByRole("textbox").fill("pgdata");
	await dialog.getByRole("button", { name: "Delete volume", exact: true }).click();
	await expect
		.poll(() => api.requests(ResourceService, "deleteVolume"))
		.toMatchObject([{ resourceId: "vol-1", environmentId: "env-1", confirmSlug: "pgdata" }]);
	expect(api.requests(ResourceService, "deleteResource")).toHaveLength(0);
});

test("a volume's row can't delete a volume in use and names what uses it", async () => {
	await setup("resources", desktop, groupsApi([volume(true)]));
	await page.getByRole("button", { name: "Actions for pgdata", exact: true }).click();
	const remove = page.getByRole("menuitem", { name: /^Delete volume/ });
	await expect.element(remove).toHaveAttribute("aria-disabled", "true");
	await expect.element(remove).toMatchTextContent("Used by api");
});

test("filtering by type Bucket lists only buckets", async () => {
	const { api } = await setup("resources", desktop, groupsApi());
	await page.getByRole("button", { name: /^Type/ }).click();
	await page.getByRole("menuitemradio", { name: /^Bucket/ }).click();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Buckets/ })).toBeVisible();
	expect(api.requests(ResourceService, "listWorkspaceResources").some((r) => r.type === ResourceType.BUCKET)).toBe(
		true,
	);
});

test("a bucket row leaves a picked version column empty", async () => {
	await setup("resources", desktop, groupsApi(), "?env=production&bucketCols=status,regions,version");
	const row = page.getByRole("table", { name: "Buckets", exact: true }).getByRole("row").filter({ hasText: "uploads" });
	await expect.element(row.getByText("—", { exact: true })).toHaveLength(1);
});

function saveDraft() {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([
			{
				id: "draft-1",
				name: "draft-api",
				slug: "draft-api",
				type: "service",
				image: "example.invalid/draft:1",
				createdMs: Date.now(),
				edits: {},
			},
		]),
	);
}

test("an environment with only a draft shows the draft and no empty state", async () => {
	saveDraft();
	await setup("resources", desktop, groupsApi([]));
	await expect.element(page.getByRole("table", { name: "Services", exact: true }).getByText("draft-api")).toBeVisible();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services\s*1$/ })).toBeVisible();
	await expect.element(page.getByText("No resources match")).not.toBeInTheDocument();
});

test("a filter that only a draft matches shows the draft and counts it in the title", async () => {
	saveDraft();
	await setup("resources", desktop, dashboardApi(), "?env=production&q=draft");
	await expect.element(page.getByRole("table", { name: "Services", exact: true }).getByText("draft-api")).toBeVisible();
	await expect.element(page.getByText("No resources match")).not.toBeInTheDocument();
});

test("a type without a group shows the empty state", async () => {
	await setup("resources", desktop, groupsApi(), "?env=production&type=database");
	await expect.element(page.getByText("No resources match")).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).not.toBeInTheDocument();
});

test("each group has its own pager, so services past the first page stay reachable", async () => {
	const { api } = await setup("resources", desktop, groupsApi([...manyServices, job, bucket]));
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services\s*30$/ })).toBeVisible();
	const services = page.getByRole("table", { name: "Services", exact: true });
	await expect.element(services.getByRole("row")).toHaveLength(26);
	const next = page.getByRole("button", { name: "Next page" }).first();
	await expect.element(next).toBeEnabled();
	await next.click();
	await expect.element(services.getByText("service-29", { exact: true })).toBeVisible();
	await expect.element(services.getByText("service-00", { exact: true })).not.toBeInTheDocument();
	const sent = api.requests(ResourceService, "listWorkspaceResources").filter((r) => r.type === ResourceType.SERVICE);
	expect(sent.some((r) => r.pageToken === "25" && r.pageSize === 25)).toBe(true);
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true })).toBeVisible();
});

test("deleting the only service on the last page goes back a page instead of hiding the pager", async () => {
	const all = manyServices.slice(0, 26);
	const api = groupsApi(all).on(ResourceService, {
		deleteResource: (request) => {
			all.splice(
				all.findIndex((r) => r.id === request.resourceId),
				1,
			);
			return {};
		},
	});
	await setup("resources", desktop, api);
	await page.getByRole("button", { name: "Next page" }).first().click();
	const services = page.getByRole("table", { name: "Services", exact: true });
	await expect.element(services.getByText("service-25", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Actions for service-25", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await dialog.getByRole("textbox").fill("service-25");
	await dialog.getByRole("button", { name: "Delete", exact: true }).click();
	await expect.element(services.getByText("service-00", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Services\s*25$/ })).toBeVisible();
});

test("a group's page size starts at its preview size and the pager offers larger ones", async () => {
	const many = Array.from({ length: 12 }, (_, i) => bucketResource(`bkt-${String(i)}`, `bucket-${String(i)}`, ""));
	const { api } = await setup("resources", desktop, groupsApi(many));
	await expect.element(page.getByRole("heading", { level: 3, name: /^Buckets\s*12$/ })).toBeVisible();
	const buckets = page.getByRole("table", { name: "Buckets", exact: true });
	await expect.element(buckets.getByRole("row")).toHaveLength(11);
	const rows = page.getByRole("group", { name: "Rows per page" }).first();
	for (const size of ["10", "25", "50", "100"])
		await expect.element(rows.getByRole("button", { name: size, exact: true })).toBeVisible();
	await rows.getByRole("button", { name: "25", exact: true }).click();
	await expect.element(buckets.getByRole("row")).toHaveLength(13);
	expect(
		api
			.requests(ResourceService, "listWorkspaceResources")
			.some((r) => r.type === ResourceType.BUCKET && r.pageSize === 25),
	).toBe(true);
});

function saveBucketDraft() {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([
			{ id: "draft-b", name: "draft-bucket", slug: "draft-bucket", type: "bucket", createdMs: Date.now(), edits: {} },
		]),
	);
}

test("a bucket draft shows under Buckets, not Services", async () => {
	saveBucketDraft();
	await setup("resources", desktop, groupsApi([]));
	await expect
		.element(page.getByRole("table", { name: "Buckets", exact: true }).getByText("draft-bucket"))
		.toBeVisible();
	await expect.element(page.getByRole("heading", { level: 3, name: /^Buckets\s*1$/ })).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).not.toBeInTheDocument();
});

test("the bucket type filter lists bucket drafts and the service type filter does not", async () => {
	saveBucketDraft();
	await setup("resources", desktop, groupsApi([]), "?env=production&type=bucket");
	await expect
		.element(page.getByRole("table", { name: "Buckets", exact: true }).getByText("draft-bucket"))
		.toBeVisible();
});

test("the service type filter leaves a bucket draft out", async () => {
	saveBucketDraft();
	await setup("resources", desktop, groupsApi([]), "?env=production&type=service");
	await expect.element(page.getByText("No resources match")).toBeVisible();
	await expect.element(page.getByText("draft-bucket")).not.toBeInTheDocument();
});

test("Browse objects in a bucket's row menu opens the bucket with its browser open", async () => {
	const { router } = await setup("resources", desktop, groupsApi());
	await page.getByRole("button", { name: "Actions for uploads", exact: true }).click();
	await page.getByRole("menuitem", { name: "Browse objects", exact: true }).click();
	expect(router.state.location.pathname).toMatch(/\/resource\/bkt-1$/);
	expect(new URLSearchParams(router.state.location.search).get("browse")).toBe("1");
});

const params = (search: string) => Object.fromEntries(new URLSearchParams(search));

test("each group keeps its own page in the URL, and a shared link opens it", async () => {
	const jobs = Array.from({ length: 12 }, (_, i) =>
		create(ResourceSchema, { ...job, id: `job-${String(i)}`, name: `report-${String(i).padStart(2, "0")}` }),
	);
	const all = [...manyServices, ...jobs];
	const first = await setup("resources", desktop, groupsApi(all));
	await page.getByRole("button", { name: "Next page" }).nth(1).click();
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true }).getByText("report-11")).toBeVisible();
	await expect
		.element(page.getByRole("table", { name: "Services", exact: true }).getByText("service-00"))
		.toBeVisible();
	const shared = first.router.state.location.search;
	expect(params(shared)).toEqual({ env: "production", jobPage: "10" });
	await first.unmount();
	await setup("resources", desktop, groupsApi(all), shared);
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true }).getByText("report-11")).toBeVisible();
});

test("an old link's page, size and columns apply to the services", async () => {
	const many = Array.from({ length: 60 }, (_, i) =>
		create(ResourceSchema, {
			...manyServices[0]!,
			id: `old-${String(i)}`,
			name: `old-${String(i).padStart(2, "0")}`,
		}),
	);
	const { api } = await setup("resources", desktop, groupsApi(many), "?env=production&page=50&size=50&cols=status");
	const services = page.getByRole("table", { name: "Services", exact: true });
	await expect.element(services.getByText("old-59", { exact: true })).toBeVisible();
	await expect.element(services.getByRole("columnheader", { name: "Version", exact: true })).not.toBeInTheDocument();
	const sent = api.requests(ResourceService, "listWorkspaceResources").filter((r) => r.type === ResourceType.SERVICE);
	expect(sent.at(-1)).toMatchObject({ pageToken: "50", pageSize: 50 });
});

test("changing a filter takes every group back to its first page", async () => {
	const { router } = await setup(
		"resources",
		desktop,
		groupsApi([...manyServices, job, bucket]),
		"?env=production&page=25&jobPage=10&bucketPage=10",
	);
	await page.getByPlaceholder("Search name, image, version").fill("service-2");
	await expect.poll(() => params(router.state.location.search)).toEqual({ env: "production", q: "service-2" });
});

test("a type filter loads only its group", async () => {
	const { api } = await setup("resources", desktop, groupsApi(), "?env=production&type=job");
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true }).getByText(job.name)).toBeVisible();
	const types = api
		.requests(ResourceService, "listWorkspaceResources")
		.filter((r) => r.pageSize > 1)
		.map((r) => r.type);
	expect([...new Set(types)]).toEqual([ResourceType.JOB]);
});

test("a job's version and deployment time are columns to pick, each group holding its own", async () => {
	const { router } = await setup("resources", desktop, groupsApi());
	const jobs = page.getByRole("table", { name: "Jobs", exact: true });
	await expect.element(jobs.getByRole("columnheader", { name: "Version", exact: true })).not.toBeInTheDocument();
	await jobs.getByRole("button", { name: "Add a column", exact: true }).click();
	for (const name of ["Version", "CPU", "Memory", "Deployed", "Image", "Created"])
		await expect.element(page.getByRole("option", { name, exact: true })).toBeVisible();
	await page.getByRole("option", { name: "Version", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(jobs.getByRole("columnheader", { name: "Version", exact: true })).toBeInTheDocument();
	expect(params(router.state.location.search)).toHaveProperty("jobCols");
	expect(params(router.state.location.search)).not.toHaveProperty("cols");
});

test("a draft opens from the resources page and is discarded from its row", async () => {
	saveDraft();
	const { router } = await setup("resources", desktop, groupsApi());
	const open = async () => {
		await page.getByRole("button", { name: "Actions for draft-api", exact: true }).click();
	};
	await open();
	await page.getByRole("menuitem", { name: "Edit draft", exact: true }).click();
	await expect.element(page.getByRole("dialog")).toBeVisible();
	expect(params(router.state.location.search)["draft"]).toBe("draft-1");
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
	await open();
	await page.getByRole("menuitem", { name: "Discard draft", exact: true }).click();
	await page
		.getByRole("alertdialog")
		.getByRole("button", { name: /Discard/ })
		.click();
	await expect.element(page.getByRole("button", { name: "Actions for draft-api" })).not.toBeInTheDocument();
});

test("at 1280px no group's table scrolls sideways with its default columns", async () => {
	const scheduled = (id: string, name: string, value: { schedule: string; timeZone: string; paused?: boolean }) =>
		create(ResourceSchema, {
			id,
			workspaceId: "wks-1",
			slug: name,
			name,
			type: ResourceType.JOB,
			environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value } } }],
			environmentStatuses: status("us-ca-1"),
		});
	const long = scheduled("job-1", "nightly-recommendations-reindex-for-every-region", {
		schedule: "15,45 3-6 * * 1-5",
		timeZone: "America/Los_Angeles",
	});
	const paused = scheduled("job-2", "invoice-export", { schedule: "0 3 * * *", timeZone: "UTC", paused: true });
	const healthy = scheduled("job-3", "cache-warmer", {
		schedule: "0 9 * * 1-5",
		timeZone: "America/Argentina/ComodRivadavia",
	});
	const finishedMs = Date.now() - 8 * 3_600_000;
	const pausedMs = Date.now() - 3 * 3_600_000;
	const api = groupsApi([...resources, long, paused, healthy, bucket]).on(ResourceService, {
		queryJobActivity: () => ({
			jobs: [
				{
					resourceId: long.id,
					lastFinishedRun: {
						id: "run-1",
						outcome: JobRunOutcome.FAILED,
						attemptCount: 1,
						exitCode: 137,
						startedAt: timestampFromMs(finishedMs - 312_000),
						finishedAt: timestampFromMs(finishedMs),
					},
					nextRuns: [timestampFromMs(Date.now() + 5 * 3_600_000)],
				},
				{
					resourceId: paused.id,
					pause: {
						pausedBy: { type: "user", id: "user-1", name: "Olivia Owner" },
						pausedAt: timestampFromMs(pausedMs),
					},
				},
				{
					resourceId: healthy.id,
					lastFinishedRun: {
						id: "run-2",
						outcome: JobRunOutcome.SUCCEEDED,
						attemptCount: 1,
						startedAt: timestampFromMs(pausedMs - 3_725_000),
						finishedAt: timestampFromMs(pausedMs - 3_600_000),
					},
				},
			],
		}),
	});
	await setup("resources", desktop, api);
	for (const [name, shown] of [
		["Services", longName],
		["Jobs", "Exit code"],
		["Buckets", "uploads"],
	] as const) {
		const table = page.getByRole("table", { name, exact: true });
		await expect.element(table).toMatchTextContent(shown);
		const scroller = table.element().parentElement!;
		await expect.poll(() => scroller.scrollWidth, { message: name }).toBeLessThanOrEqual(scroller.clientWidth);
	}
	const jobs = page.getByRole("table", { name: "Jobs", exact: true });
	for (const value of ["Scheduled", "Failed", "137", "8h ago", "took 5m 12s", "by Olivia Owner", "3h ago"])
		await expect.element(jobs.getByText(value, { exact: true })).toBeVisible();
	const zone = jobs.getByText("America/Los_Angeles", { exact: true });
	const cell = zone.element().closest("[role=cell], td")!;
	expect(zone.element().scrollWidth).toBe(zone.element().clientWidth);
	expect(zone.element().getBoundingClientRect().right).toBeLessThanOrEqual(cell.getBoundingClientRect().right);
	const schedule = jobs.getByText(/^At 15 and 45 minutes/);
	expect(schedule.element().scrollWidth).toBeGreaterThan(schedule.element().clientWidth);
	await schedule.hover();
	await expect.element(page.getByText(/^At 15 and 45 minutes/)).toHaveLength(2);
	const longZone = page.getByText("America/Argentina/ComodRivadavia", { exact: true });
	expect(longZone.element().scrollWidth).toBeGreaterThan(longZone.element().clientWidth);
	expect(longZone.element().getBoundingClientRect().right).toBeLessThanOrEqual(cell.getBoundingClientRect().right);
	expect(longZone.element().previousElementSibling!.clientWidth).toBeGreaterThanOrEqual(40);
	await longZone.hover();
	await expect.element(longZone).toHaveLength(2);
});

const running = create(DeploymentSchema, {
	id: "dep-job",
	resourceId: job.id,
	environmentId: "env-1",
	status: DeploymentStatus.RUNNING,
	createdAt: timestampFromMs(Date.now() - 3_600_000),
	placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
	spec: {
		spec: {
			case: "job",
			value: {
				schedule: "0 3 * * *",
				timeZone: "UTC",
				build: { type: "image", image: "registry.example.com/report:1" },
				regions: { "us-ca-1": { cpu: "100m", memory: "128Mi" } },
			},
		},
	},
});

const deployedJob = (health: ResourceStatus) =>
	create(ResourceSchema, {
		id: job.id,
		workspaceId: job.workspaceId,
		slug: job.slug,
		name: job.name,
		type: job.type,
		environments: job.environments,
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: health,
				regions: [{ region: "us-ca-1", deploymentId: running.id, servingDeploymentId: running.id }],
			},
		],
	});

test("a job restarts from its row with the default columns", async () => {
	const api = groupsApi([deployedJob(ResourceStatus.HEALTHY)]).on(DeploymentService, {
		getDeployment: () => ({ deployment: running }),
		createDeployment: () => ({}),
	});
	await setup("resources", desktop, api);
	await page.getByRole("button", { name: `Actions for ${job.name}`, exact: true }).click();
	const restart = page.getByRole("menuitem", { name: /^Restart/ });
	await expect.element(restart).not.toHaveAttribute("aria-disabled", "true");
	await restart.click();
	await page
		.getByRole("dialog")
		.getByRole("button", { name: /^(Restart|Redeploy)/ })
		.click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toMatchObject([{ resourceId: job.id }]);
});

test("a degraded job whose last run passed reads Degraded", async () => {
	const api = groupsApi([deployedJob(ResourceStatus.DEGRADED)]).on(ResourceService, {
		queryJobActivity: () => ({
			jobs: [{ resourceId: job.id, lastFinishedRun: { id: "run-1", outcome: JobRunOutcome.SUCCEEDED } }],
		}),
	});
	await setup("resources", desktop, api);
	const row = page.getByRole("table", { name: "Jobs", exact: true }).getByRole("row").filter({ hasText: job.name });
	await expect.element(row.getByText("Degraded", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Scheduled", { exact: true })).not.toBeInTheDocument();
});

test("a job's name is a link to it", async () => {
	await setup("resources", desktop, groupsApi());
	await expect
		.element(page.getByRole("link", { name: job.name, exact: true }))
		.toHaveAttribute("href", "/org/org-1/wks/wks-1/resource/job-1?env=production");
});

test.each([
	["Services", longName, "res-0"],
	["Jobs", job.name, "job-1"],
	["Buckets", "uploads", "bkt-1"],
])("a row of %s opens its resource in the shown environment", async (table, name, id) => {
	const api = groupsApi().on(EnvironmentService, {
		listEnvironments: () => ({
			environments: ["production", "staging"].map((slug, i) => ({
				id: `env-${String(i + 1)}`,
				workspaceId: "wks-1",
				slug,
				name: slug,
			})),
		}),
	});
	const { router } = await setup("resources", desktop, api, "?env=staging");
	const row = page.getByRole("table", { name: table, exact: true }).getByRole("row").filter({ hasText: name });
	await row.getByRole("cell").first().click();
	await expect.poll(() => router.state.location.pathname).toMatch(new RegExp(`/resource/${id}$`));
	expect(params(router.state.location.search)).toEqual({ env: "staging" });
});

test("a workspace without environments lists its resources", async () => {
	const api = groupsApi().on(EnvironmentService, { listEnvironments: () => ({ environments: [] }) });
	await setup("resources", desktop, api, "");
	await expect.element(page.getByRole("table", { name: "Services", exact: true }).getByText(longName)).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true }).getByText(job.name)).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Buckets", exact: true }).getByText("uploads")).toBeVisible();
});

test("environments that fail to load are reported above the resources", async () => {
	const api = groupsApi().on(EnvironmentService, {
		listEnvironments: () => {
			throw new ConnectError("environments unavailable", Code.Internal);
		},
	});
	await setup("resources", desktop, api, "");
	await expect.element(page.getByRole("alert")).toMatchTextContent(/environments/);
	await expect.element(page.getByRole("table", { name: "Services", exact: true }).getByText(longName)).toBeVisible();
});

test("jobs keep their reservations when the services fail to load", async () => {
	const api = groupsApi().on(ResourceService, {
		listWorkspaceResources: (request) => {
			if (request.type === ResourceType.SERVICE) throw new ConnectError("no services", Code.Internal);
			const found = request.type === ResourceType.JOB ? [job] : [];
			return { resources: found, totalCount: found.length, facets: request.includeFacets ? {} : undefined };
		},
		listResourceAllocations: () => ({
			coverage: { reportingClusters: 1 },
			resources: [{ resourceId: job.id, cpuMillicores: 250n }],
		}),
	});
	await setup("resources", desktop, api, "?env=production&jobCols=status,reserved-cpu");
	const row = page.getByRole("table", { name: "Jobs", exact: true }).getByRole("row").filter({ hasText: job.name });
	await expect.element(row).toMatchTextContent("0.25 vCPU");
});

test("reservations that fail to load read Unavailable in their cells and leave the table in place", async () => {
	const api = groupsApi().on(ResourceService, {
		listResourceAllocations: () => {
			throw new ConnectError("reservations unavailable", Code.Internal);
		},
	});
	await setup("resources", desktop, api, "?env=production&jobCols=status,reserved-cpu");
	const row = page.getByRole("table", { name: "Jobs", exact: true }).getByRole("row").filter({ hasText: job.name });
	await expect.element(row).toMatchTextContent("Unavailable");
	expect(page.getByRole("alert").elements()).toHaveLength(0);
});

test("with only buckets shown the reservations request names no resource", async () => {
	const { api } = await setup("resources", desktop, groupsApi(), "?env=production&type=bucket");
	await expect.poll(() => api.requests(ResourceService, "listResourceAllocations")).toHaveLength(1);
	expect(api.requests(ResourceService, "listResourceAllocations")[0]).toMatchObject({
		resourceIds: ["00000000-0000-0000-0000-000000000000"],
		pageSize: 1,
	});
});

test("jobs page in tens, twenty-fives or fifties, and an old hundred falls back to ten", async () => {
	const jobs = Array.from({ length: 60 }, (_, i) =>
		create(ResourceSchema, { ...job, id: `job-${String(i)}`, name: `report-${String(i).padStart(2, "0")}` }),
	);
	const { api } = await setup("resources", desktop, groupsApi(jobs), "?env=production&jobSize=100");
	const rows = page.getByRole("group", { name: "Rows per page" });
	for (const size of ["10", "25", "50"])
		await expect.element(rows.getByRole("button", { name: size, exact: true })).toBeVisible();
	await expect.element(rows.getByRole("button", { name: "100", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true }).getByRole("row")).toHaveLength(11);
	const sizes = api.requests(ResourceService, "queryJobActivity").map((r) => r.resourceIds.length);
	expect(Math.max(...sizes)).toBe(10);
});

test("a service row names the volume it mounts in the selected environment", async () => {
	const withVolume = create(ResourceSchema, {
		id: "svc-pg",
		workspaceId: "wks-1",
		slug: "postgres",
		name: "postgres",
		type: ResourceType.SERVICE,
		environments: [{ environmentId: "env-1", attachedVolume: { volumeId: "vol-1", volumeName: "pgdata" } }],
		environmentStatuses: status("us-ca-1"),
	});
	await setup("resources", desktop, groupsApi([withVolume, ...resources]));
	const rows = page.getByRole("table", { name: "Services", exact: true }).getByRole("row");
	await expect.element(rows.filter({ hasText: "postgres" }).getByText("pgdata", { exact: true })).toBeVisible();
	expect(document.querySelectorAll('[data-slot="volume-label"]')).toHaveLength(1);
});

test("attached volumes are left out until the Volume type is chosen", async () => {
	const { api } = await setup("resources", desktop, groupsApi([...everything, volume(true)]));
	const volumeRequest = () =>
		api
			.requests(ResourceService, "listWorkspaceResources")
			.findLast((r) => r.type === ResourceType.VOLUME && r.includeTotalCount);
	await expect.poll(volumeRequest).toMatchObject({
		hideAttachedVolumes: true,
		attachedVolumesEnvironmentId: "env-1",
	});
	await page.getByRole("button", { name: /^Type/ }).click();
	await page.getByRole("menuitemradio", { name: /^Volume/ }).click();
	await expect.poll(volumeRequest).toMatchObject({ hideAttachedVolumes: false, attachedVolumesEnvironmentId: "env-1" });
});

test("the volumes' loading rows leave out the attached ones", async () => {
	const types = [{ type: ResourceType.VOLUME, count: 3 }];
	const api = groupsApi().on(ResourceService, {
		listWorkspaceResources: async (request) => {
			if (request.type === ResourceType.VOLUME) await new Promise<never>(() => {});
			return { facets: { types, attachedVolumes: 2 } };
		},
	});
	await setup("resources", desktop, api);
	const rows = () => page.getByRole("table", { name: "Volumes", exact: true }).getByRole("row").elements().length;
	// The header and one loading row.
	await expect.poll(rows).toBe(2);
});

test("a deleted volume's row says how long is left and restores it", async () => {
	const deleted = volume();
	deleted.environments[0]!.volume = create(VolumeStateSchema, {
		deleteAfter: timestampFromMs(Date.now() + 46.5 * 60 * 60 * 1000),
	});
	const { api } = await setup(
		"resources",
		desktop,
		groupsApi([deleted]).on(ResourceService, { restoreVolume: () => ({}) }),
	);
	const row = page.getByRole("table", { name: "Volumes", exact: true }).getByRole("row").filter({ hasText: "pgdata" });
	await expect.element(row.getByText("47 hours left to restore", { exact: true })).toBeVisible();
	await row.getByRole("button", { name: "Restore", exact: true }).click();
	await expect
		.poll(() => api.requests(ResourceService, "restoreVolume"))
		.toMatchObject([{ resourceId: "vol-1", environmentId: "env-1" }]);
});
