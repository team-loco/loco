import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { bucketApi, object, renderSections, type StoredObject } from "./sections-fixture";

const store = (): StoredObject[] => [
	object("readme.txt", 12),
	object("photos/cat.png", 1_234_567),
	object("photos/dog.png", 2000),
	object("photos/2026/trip.jpg", 5000),
	object("docs/a.pdf", 300),
];

/** Replaces the clipboard's write, which settles once the promised text it is given does, and lists the texts written. */
function spyWrites() {
	const written: string[] = [];
	const write = vi.spyOn(navigator.clipboard, "write").mockImplementation(async ([item]) => {
		written.push(await (await item!.getType("text/plain")).text());
	});
	onTestFinished(() => {
		write.mockRestore();
	});
	return { write, written };
}

const param = (name: string) => new URLSearchParams(location.search).get(name);

const requestedPrefixes = (api: ReturnType<typeof bucketApi>) =>
	api.requests(ResourceService, "listBucketObjects").map((request) => request.prefix);

test("the gate shows the count and size and lists nothing until asked", async () => {
	const api = bucketApi(store(), { objects: 48210, sizeBytes: 13_300_000_000 });
	await renderSections(api);
	await expect.element(page.getByText("48,210 objects, 12.4 GiB")).toBeVisible();
	const gauges = api
		.requests(ObservabilityService, "queryMetrics")
		.map((request) => request.params!)
		.filter((params) => params.aggregation === "max");
	expect([...new Set(gauges.map((params) => `${params.metricName} ${params.aggregation}`))].toSorted()).toEqual([
		"rustfs_bucket_usage_objects_total max",
		"rustfs_bucket_usage_usage_bytes max",
	]);
	expect(api.requests(ResourceService, "listBucketObjects")).toHaveLength(0);
	await page.getByRole("button", { name: "Browse objects" }).click();
	await expect.element(page.getByRole("row", { name: "Details for readme.txt" })).toBeVisible();
	expect(requestedPrefixes(api)).toEqual([""]);
	expect(api.requests(ResourceService, "listBucketObjects")[0]).toMatchObject({ pageSize: 50, environmentId: "env-1" });
	expect(param("browse")).toBe("1");
});

test("retry keeps the listing error visible until the response arrives", async () => {
	const api = bucketApi(store());
	const held = api.hold<{ objects: [] }>();
	const error = new ConnectError("storage unavailable", Code.Internal);
	api.on(ResourceService, {
		listBucketObjects: async () => {
			if (requestedPrefixes(api).length === 1) throw error;
			return await held.response;
		},
	});
	await renderSections(api, { query: "?browse=1" });
	const alert = page.getByRole("alert").filter({ hasText: "Couldn’t load objects" });
	await expect.element(alert).toBeVisible();
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => requestedPrefixes(api)).toEqual(["", ""]);
	await expect
		.element(alert.getByRole("button", { name: "Retrying", exact: true }))
		.toHaveAttribute("aria-busy", "true");
	held.release({ objects: [] });
	await expect.element(page.getByText("No objects yet")).toBeVisible();
});

test("a gate without usage data says so instead of showing zeros", async () => {
	await renderSections(bucketApi(store()));
	await expect.element(page.getByText("Object counts aren't available yet")).toBeVisible();
});

test("a count of zero says it may trail uploads", async () => {
	await renderSections(bucketApi([object("photos/cat.png", 12)], { objects: 0, sizeBytes: 0 }));
	await expect.element(page.getByText("0 objects, 0 B", { exact: true })).toBeVisible();
	await expect
		.element(page.getByText("The count is approximate and may take 5 to 10 minutes to catch up."))
		.toBeVisible();
	await expect.element(page.getByText("No objects yet")).not.toBeInTheDocument();
});

test("folders list first and open on a click, and crumbs lead back", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api);
	await page.getByRole("button", { name: "Browse objects" }).click();
	const rows = page.getByRole("row");
	await expect.element(page.getByRole("row", { name: "Open folder docs/" })).toBeVisible();
	expect(rows.nth(1).element().getAttribute("aria-label")).toBe("Open folder docs/");
	await page.getByRole("row", { name: "Open folder photos/" }).click();
	await expect.element(page.getByRole("row", { name: "Details for cat.png" })).toBeVisible();
	expect(requestedPrefixes(api).at(-1)).toBe("photos/");
	expect(param("path")).toBe("photos/");
	await page.getByRole("row", { name: "Open folder 2026/" }).click();
	await expect.element(page.getByRole("row", { name: "Details for trip.jpg" })).toBeVisible();
	const folder = page.getByRole("navigation", { name: "Folder" });
	await expect.element(folder.getByRole("button", { name: "2026" })).toHaveAttribute("aria-current", "page");
	await folder.getByRole("button", { name: "photos" }).click();
	await expect.element(page.getByRole("row", { name: "Details for cat.png" })).toBeVisible();
	await folder.getByRole("button", { name: "uploads" }).click();
	await expect.element(page.getByRole("row", { name: "Details for readme.txt" })).toBeVisible();
	expect(requestedPrefixes(api).at(-1)).toBe("");
});

test("the filter sends the folder plus what was typed as the prefix", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api, { query: "?browse=1&path=photos%2F" });
	await expect.element(page.getByRole("row", { name: "Details for dog.png" })).toBeVisible();
	await userEvent.fill(page.getByLabelText("Filter this folder"), "ca");
	await expect.poll(() => requestedPrefixes(api).at(-1)).toBe("photos/ca");
	await expect.element(page.getByRole("row", { name: "Details for cat.png" })).toBeVisible();
	await expect.element(page.getByRole("row", { name: "Details for dog.png" })).not.toBeInTheDocument();
	await userEvent.fill(page.getByLabelText("Filter this folder"), "zz");
	await expect.element(page.getByText("Nothing in this folder starts with “zz”.")).toBeVisible();
});

test("Load the next 50 asks for the next page and adds its rows", async () => {
	const many = Array.from({ length: 120 }, (_, i) => object(`bulk/file-${String(i).padStart(3, "0")}.txt`));
	const api = bucketApi(many, { objects: 120, sizeBytes: 120_000 });
	await renderSections(api, { query: "?browse=1&path=bulk%2F" });
	await expect.element(page.getByRole("row", { name: "Details for file-049.txt" })).toBeVisible();
	expect(page.getByRole("row", { name: /^Details for/ }).elements()).toHaveLength(50);
	await page.getByRole("button", { name: "Load the next 50" }).click();
	await expect.element(page.getByRole("row", { name: "Details for file-099.txt" })).toBeVisible();
	expect(page.getByRole("row", { name: /^Details for/ }).elements()).toHaveLength(100);
	const [first, second] = api.requests(ResourceService, "listBucketObjects");
	expect(first?.pageToken).toBe("");
	expect(second).toMatchObject({ prefix: "bulk/", pageToken: "50" });
	await page.getByRole("button", { name: "Load the next 50" }).click();
	await expect.element(page.getByRole("row", { name: "Details for file-119.txt" })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Load the next 50" })).not.toBeInTheDocument();
});

test("an object opens a drawer with its key, size and time and steps to its neighbours", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api, { query: "?browse=1&path=photos%2F" });
	await page.getByRole("row", { name: "Details for cat.png" }).click();
	const drawer = page.getByRole("dialog");
	await expect.element(drawer.getByText("photos/cat.png")).toBeVisible();
	await expect.element(drawer.getByText("1.2 MiB (1,234,567 bytes)")).toBeVisible();
	await expect.element(drawer.getByText("Last modified")).toBeVisible();
	await expect.element(drawer.getByText("3h ago", { exact: false })).toBeVisible();
	expect(param("obj")).toBe("photos/cat.png");
	await expect.element(drawer.getByRole("button", { name: "Previous object" })).toBeDisabled();
	await drawer.getByRole("button", { name: "Next object" }).click();
	await expect.element(drawer.getByText("2 KiB (2,000 bytes)")).toBeVisible();
	await expect.element(drawer.getByRole("button", { name: "Next object" })).toBeDisabled();
});

test("Download opens its window in the click and sends it to a link of the API's default lifetime", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	const replace = vi.fn();
	const popup = { opener: {}, location: { replace }, close: vi.fn() } as unknown as Window;
	const open = vi.spyOn(window, "open").mockReturnValue(popup);
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	const drawer = page.getByRole("dialog");
	await drawer.getByRole("button", { name: "Download" }).click();
	await expect.poll(() => replace.mock.calls.length).toBe(1);
	expect(open).toHaveBeenCalledTimes(1);
	expect(open.mock.calls[0]?.[0]).toBe("about:blank");
	expect(replace).toHaveBeenCalledWith("https://s3.test/readme.txt?signature=abc");
	expect(popup.opener).toBeNull();
	const requests = api.requests(ResourceService, "getBucketObjectURL");
	expect(requests).toEqual([
		expect.objectContaining({ resourceId: "res-bucket", environmentId: "env-1", key: "readme.txt" }),
	]);
	expect(requests[0]?.lifetime).toBeUndefined();
});

test("Copy link starts from the API's default lifetime, asks for the picked one and names it", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	api.on(ConfigService, { getConfig: () => ({ bucketLinkLifetime: { seconds: 900n } }) });
	const { written } = spyWrites();
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	const drawer = page.getByRole("dialog");
	const choice = (name: string) => drawer.getByRole("button", { name, exact: true });
	const lifetimes = () =>
		api.requests(ResourceService, "getBucketObjectURL").map((request) => request.lifetime?.seconds);
	await expect.element(choice("15 minutes")).toHaveAttribute("aria-pressed", "true");
	await expect.element(choice("1 hour")).toBeVisible();
	await drawer.getByRole("button", { name: "Copy link" }).click();
	await expect.element(page.getByText("Copied a link to readme.txt that works for 15 minutes")).toBeVisible();
	expect(written).toEqual(["https://s3.test/readme.txt?signature=abc"]);
	expect(lifetimes()).toEqual([900n]);
	await choice("7 days").click();
	await drawer.getByRole("button", { name: /^(Copy link|Copied)$/ }).click();
	await expect.element(page.getByText("Copied a link to readme.txt that works for 7 days")).toBeVisible();
	expect(lifetimes()).toEqual([900n, 604800n]);
});

test("without the API's default, a link starts from 1 hour", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	api.on(ConfigService, {
		getConfig: () => {
			throw new ConnectError("config is unavailable", Code.Unavailable);
		},
	});
	spyWrites();
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	const drawer = page.getByRole("dialog");
	await expect
		.element(drawer.getByRole("button", { name: "1 hour", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await drawer.getByRole("button", { name: "Copy link" }).click();
	await expect.element(page.getByText("Copied a link to readme.txt that works for 1 hour")).toBeVisible();
	expect(api.requests(ResourceService, "getBucketObjectURL")[0]?.lifetime?.seconds).toBe(3600n);
});

test("every lifetime stays inside the drawer on a narrow screen with large text", async () => {
	const { innerWidth, innerHeight } = window;
	document.documentElement.style.fontSize = "20px";
	onTestFinished(async () => {
		document.documentElement.style.fontSize = "";
		await page.viewport(innerWidth, innerHeight);
	});
	await page.viewport(320, 800);
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	api.on(ConfigService, { getConfig: () => ({ bucketLinkLifetime: { seconds: 900n } }) });
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	const drawer = page.getByRole("dialog");
	const right = (name: string) =>
		drawer.getByRole("button", { name, exact: true }).element().getBoundingClientRect().right;
	await expect.element(drawer.getByRole("button", { name: "15 minutes", exact: true })).toBeVisible();
	const edge = () => drawer.element().getBoundingClientRect().right;
	for (const name of ["15 minutes", "1 hour", "1 day", "7 days", "Copy link"]) {
		await expect.poll(() => right(name) <= edge(), { message: name }).toBe(true);
	}
	expect(edge()).toBeLessThanOrEqual(320);
});

test("the next object starts from the default lifetime and does not read as copied", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	spyWrites();
	await renderSections(api, { query: "?browse=1&path=photos%2F&obj=photos%2Fcat.png" });
	const drawer = page.getByRole("dialog");
	const week = drawer.getByRole("button", { name: "7 days", exact: true });
	await week.click();
	await drawer.getByRole("button", { name: "Copy link" }).click();
	await expect.element(drawer.getByRole("button", { name: "Copied", exact: true })).toBeVisible();
	(drawer.getByRole("button", { name: "Next object" }).element() as HTMLButtonElement).click();
	await expect.element(drawer.getByText("photos/dog.png")).toBeVisible();
	expect(drawer.getByRole("button", { name: "Copied", exact: true }).query()).toBeNull();
	await expect.element(week).toHaveAttribute("aria-pressed", "false");
	await expect
		.element(drawer.getByRole("button", { name: "1 hour", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
});

test("Copy link starts the clipboard write in the click, before the API answers", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	const held = api.hold<{ url: string }>();
	api.on(ResourceService, { getBucketObjectURL: async () => await held.response });
	const { write, written } = spyWrites();
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	await page.getByRole("dialog").getByRole("button", { name: "Copy link" }).click();
	expect(write).toHaveBeenCalledTimes(1);
	expect(written).toEqual([]);
	held.release({ url: "https://s3.test/late" });
	await expect.poll(() => written).toEqual(["https://s3.test/late"]);
	await expect.element(page.getByText("Copied a link to readme.txt that works for 1 hour")).toBeVisible();
});

test("a link the API refuses shows one error and copies nothing", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	api.on(ResourceService, {
		getBucketObjectURL: () => {
			throw new ConnectError("object not found", Code.NotFound);
		},
	});
	const { written } = spyWrites();
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	await page.getByRole("dialog").getByRole("button", { name: "Copy link" }).click();
	await expect.element(page.getByText("Object not found.")).toBeVisible();
	expect(written).toEqual([]);
	await expect.element(page.getByText("Couldn't copy.", { exact: false })).not.toBeInTheDocument();
});

test("deleting an object asks first, then removes its row", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api, { query: "?browse=1&path=photos%2F" });
	await page.getByRole("row", { name: "Details for dog.png" }).click();
	await page.getByRole("dialog").getByRole("button", { name: "Delete object" }).click();
	expect(api.requests(ResourceService, "deleteBucketObject")).toHaveLength(0);
	await page.getByRole("alertdialog").getByRole("button", { name: "Delete object" }).click();
	await expect.element(page.getByRole("row", { name: "Details for dog.png" })).not.toBeInTheDocument();
	expect(api.requests(ResourceService, "deleteBucketObject")).toEqual([
		expect.objectContaining({ resourceId: "res-bucket", environmentId: "env-1", key: "photos/dog.png" }),
	]);
	await expect.element(page.getByRole("row", { name: "Details for cat.png" })).toBeVisible();
	expect(param("obj")).toBeNull();
});

test("cancelling the confirmation keeps the object", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	await page.getByRole("dialog").getByRole("button", { name: "Delete object" }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Cancel" }).click();
	expect(api.requests(ResourceService, "deleteBucketObject")).toHaveLength(0);
});

test("an empty bucket says there are no objects", async () => {
	const api = bucketApi([], { objects: 0, sizeBytes: 0 });
	await renderSections(api);
	await page.getByRole("button", { name: "Browse objects" }).click();
	await expect.element(page.getByText("No objects yet")).toBeVisible();
	await expect
		.element(page.getByText("Use an S3 client with the bucket's connection details to upload objects."))
		.toBeVisible();
	expect(page.getByRole("row", { name: /^Details for/ }).elements()).toHaveLength(0);
});

test("a reader browses objects and gets links, and cannot delete", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	const { written } = spyWrites();
	await renderSections(api, { canWrite: false });
	await page.getByRole("button", { name: "Browse objects" }).click();
	await page.getByRole("row", { name: "Details for readme.txt" }).click();
	const drawer = page.getByRole("dialog");
	await expect.element(drawer.getByRole("button", { name: "Delete object" })).toBeDisabled();
	await drawer.getByRole("button", { name: "Copy link" }).click();
	await expect.poll(() => written).toHaveLength(1);
	expect(api.requests(ResourceService, "listBucketObjects")).not.toHaveLength(0);
	expect(api.requests(ResourceService, "deleteBucketObject")).toHaveLength(0);
});

test("a leading slash in the filter is dropped before the prefix is sent", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api, { query: "?browse=1" });
	await page.getByRole("textbox", { name: "Filter this folder" }).fill("/rea");
	await expect.poll(() => requestedPrefixes(api).at(-1)).toBe("rea");
});

test("deleting an object refreshes the stored size and count", async () => {
	const api = bucketApi(store(), { objects: 5, sizeBytes: 9000 });
	await renderSections(api, { query: "?browse=1&obj=readme.txt" });
	await expect.poll(() => api.requests(ObservabilityService, "queryMetrics").length).toBeGreaterThan(0);
	const before = api.requests(ObservabilityService, "queryMetrics").length;
	await page.getByRole("dialog").getByRole("button", { name: "Delete object" }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Delete object" }).click();
	await expect.poll(() => api.requests(ObservabilityService, "queryMetrics").length).toBeGreaterThan(before);
});
