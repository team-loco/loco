import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { TimeDisplay } from "@gen/loco/user/v1/preferences_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	ClusterStorageSchema,
	ClusterStorageWarningType,
	ClusterVolumePoolSchema,
	ObjectStoreSchema,
	ObjectStoreState,
	StorageAdminService,
	StorageKind,
	StorageProblemOrder,
	StorageProblemSchema,
	StorageProblemType,
} from "@gen/loco/admin/v1/storage_pb";
import { ClusterAdminService, ClusterSchema, ClusterRole } from "@gen/loco/cluster/v1/cluster_pb";
import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { SystemClusterDetail } from "@/pages/system/ClusterDetail";
import { SystemOverview } from "@/pages/system/Overview";
import { SystemStorage } from "@/pages/system/Storage";

import { renderConsole } from "../fixture";
import { systemApi } from "./system-fixture";

const since = timestampFromMs(Date.parse("2026-12-30T10:00:00Z"));

const lost = create(StorageProblemSchema, {
	type: StorageProblemType.VOLUME_LOST,
	kind: StorageKind.VOLUME,
	resourceId: "res-lost",
	name: "pgdata",
	orgId: "org-1",
	orgName: "Acme",
	workspaceName: "payments",
	environmentId: "env-1",
	environmentName: "production",
	clusterId: "cluster-1",
	clusterName: "us-ca-1",
	region: "us-ca-1",
	message: "The volume's disk is gone from the cluster.",
	detail: "persistentvolume not found",
	since,
});
const notReady = create(StorageProblemSchema, {
	...lost,
	type: StorageProblemType.BUCKET_NOT_READY,
	kind: StorageKind.BUCKET,
	resourceId: "res-bucket",
	name: "uploads",
	message: "The cluster could not set up the bucket.",
	detail: "",
});

const countedAt = timestampFromMs(Date.parse("2027-01-15T12:00:00Z"));

const healthyInit = {
	countedAt,
	clusterId: "cluster-1",
	clusterName: "us-ca-1",
	region: "us-ca-1",
	volumesEnabled: true,
	backupsEnabled: true,
	volumeCount: 3n,
	volumeBytes: 42n * 1024n ** 3n,
	failingBackupCount: 2n,
	bucketCount: 1n,
	problemCount: 4n,
	objectStore: {},
};
const healthy = create(ClusterStorageSchema, healthyInit);

function storageApi(problems = [lost, notReady], clusters = [healthy]) {
	const api = systemApi();
	// UTC, for times that read the same on every machine.
	api.preferences.account = { timeDisplay: TimeDisplay.UTC };
	return api.on(ClusterAdminService, { listClusters: () => ({ clusters: [] }) }).on(StorageAdminService, {
		listClusterStorage: () => ({ clusters }),
		listStorageProblems: () => ({ problems, totalCount: problems.length }),
	});
}

async function setup(api = storageApi(), route = "/system/storage") {
	await page.viewport(1280, 900);
	return await renderConsole(
		<Routes>
			<Route path="system" element={<SystemOverview />} />
			<Route path="system/storage" element={<SystemStorage />} />
			<Route path="system/clusters/:clusterId" element={<SystemClusterDetail />} />
		</Routes>,
		{ api, route },
	);
}

const problems = () => page.getByRole("table", { name: "Storage problems" });

test("each problem names the volume or bucket, what is wrong and where", async () => {
	await setup();
	const row = problems().getByRole("row", { name: /pgdata/ });
	await expect.element(row).toMatchTextContent(/Disk lost.*Acme.*payments.*production.*us-ca-1/);
	await expect.element(problems().getByRole("row", { name: /uploads/ })).toMatchTextContent("Bucket not set up");
});

test("filters, search and sorting ask the server", async () => {
	const { api } = await setup();
	await expect.element(problems().getByText("pgdata")).toBeVisible();
	const last = () => api.requests(StorageAdminService, "listStorageProblems").at(-1);
	expect(last()).toMatchObject({ orderBy: StorageProblemOrder.UNSPECIFIED, descending: true, types: [] });

	await page.getByRole("button", { name: /^Problem:/ }).click();
	await page.getByRole("menuitemradio", { name: "Backup failed" }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => last()?.types).toEqual([StorageProblemType.BACKUP_FAILED]);

	await page.getByRole("button", { name: /^Kind:/ }).click();
	await page.getByRole("menuitemradio", { name: "Buckets" }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => last()?.kind).toBe(StorageKind.BUCKET);

	await userEvent.fill(page.getByRole("textbox", { name: "Search storage problems" }), "acme");
	await expect.poll(() => last()?.query).toBe("acme");

	await problems().getByRole("button", { name: "Organization" }).click();
	await expect.poll(() => last()?.orderBy).toBe(StorageProblemOrder.ORGANIZATION);
});

test("a problem opens with its cause, what to do, its docs section and its organization", async () => {
	await setup();
	await problems().getByText("pgdata").click();
	const drawer = page.getByRole("dialog");
	await expect.element(drawer.getByText("persistentvolume not found")).toBeVisible();
	await expect.element(drawer.getByText(/restore it into a new volume/)).toBeVisible();
	await expect
		.element(drawer.getByRole("link", { name: "Docs" }))
		.toHaveAttribute("href", expect.stringMatching(/\/operations\/alerts\/#volumelost$/));
	await expect.element(drawer.getByRole("link", { name: "Acme" })).toHaveAttribute("href", "/system/orgs/org-1");
});

test("a problem without a cause says so", async () => {
	await setup();
	await problems().getByText("uploads").click();
	await expect.element(page.getByRole("dialog").getByText("The cluster gave no cause.")).toBeVisible();
});

test("an empty list says there is no problem", async () => {
	await setup(storageApi([]));
	await expect.element(page.getByText("No volume or bucket problems")).toBeVisible();
});

test("a list that failed to load does not say there is no problem", async () => {
	const api = storageApi().on(StorageAdminService, {
		listStorageProblems: () => {
			throw new ConnectError("boom", Code.Internal);
		},
	});
	await setup(api);
	await expect.element(page.getByText("Couldn’t load the storage problems")).toBeVisible();
	expect(page.getByText("No volume or bucket problems").query()).toBeNull();
});

test("a cluster row says when there are no metrics and links its failing backups to the list", async () => {
	const { api } = await setup();
	const row = page.getByRole("table", { name: "Storage by cluster" }).getByRole("row", { name: /us-ca-1/ });
	await expect.element(row).toMatchTextContent("No metrics");
	await row.getByRole("link", { name: "2 failing" }).click();
	await expect
		.poll(() => api.requests(StorageAdminService, "listStorageProblems").at(-1))
		.toMatchObject({ clusterId: "cluster-1", types: [StorageProblemType.BACKUP_FAILED] });
});

const storeRow = async (objectStore: MessageInitShape<typeof ObjectStoreSchema>) => {
	const cluster = create(ClusterStorageSchema, { ...healthyInit, objectStore });
	await setup(storageApi([], [cluster]));
	return page.getByRole("table", { name: "Storage by cluster" }).getByRole("row", { name: /us-ca-1/ });
};
const sizes = { sizeBytes: 10n * 1024n ** 3n, usedBytes: 9n * 1024n ** 3n };

test("a full object store shows what it uses", async () => {
	const row = await storeRow({ ...sizes, state: ObjectStoreState.OK, nearFull: true });
	await expect.element(row).toMatchTextContent(/9 GiB of 10 GiB used.*Nearly full/);
});

test("an object store whose state is unknown says no metrics, even with a known size", async () => {
	const row = await storeRow(sizes);
	await expect.element(row).toMatchTextContent("No metrics");
	await expect.element(row).not.toMatchTextContent("of 10 GiB used");
});

test("an object store that is down says so", async () => {
	const row = await storeRow({ ...sizes, state: ObjectStoreState.DOWN, desiredPodCount: 3 });
	await expect.element(row).toMatchTextContent(/Down.*0 of 3 pods ready/);
});

test("a degraded object store says what it is missing", async () => {
	const row = await storeRow({
		...sizes,
		state: ObjectStoreState.DEGRADED,
		readyPodCount: 2,
		desiredPodCount: 3,
		offlineDiskCount: 2,
	});
	await expect.element(row).toMatchTextContent(/Degraded.*2 of 3 pods ready.*2 disks offline/);
});

test("a cluster that stopped reporting says when it was last heard from", async () => {
	const silent = create(ClusterStorageSchema, { ...healthyInit, silentSince: countedAt });
	await setup(storageApi([], [silent]));
	const row = page.getByRole("table", { name: "Storage by cluster" }).getByRole("row", { name: /us-ca-1/ });
	await expect.element(row).toMatchTextContent(/Last heard from.*Jan 15, 12:00:00 UTC/);
});

test("before the first count, a cluster shows no totals", async () => {
	const uncounted = create(ClusterStorageSchema, { ...healthyInit, countedAt: undefined });
	await setup(
		clusterPageApi().on(StorageAdminService, { listClusterStorage: () => ({ clusters: [uncounted] }) }),
		"/system/clusters/cluster-1",
	);
	const section = page.getByRole("region", { name: "Storage" });
	await expect.element(section).toMatchTextContent("BucketsNot counted yet");
	await expect.element(section).toMatchTextContent("ProblemsNot counted yet");
});

test("without object store metrics, a cluster without a store still says it has none", async () => {
	const bare = create(ClusterStorageSchema, {
		...healthyInit,
		clusterId: "cluster-2",
		clusterName: "eu-de-1",
		objectStore: undefined,
	});
	await setup(
		storageApi([], [healthy, bare]).on(StorageAdminService, {
			listClusterStorage: () => ({ clusters: [healthy, bare], objectStoreMetricsUnavailable: true }),
		}),
	);
	const table = page.getByRole("table", { name: "Storage by cluster" });
	await expect.element(table.getByRole("row", { name: /us-ca-1/ })).toMatchTextContent("Metrics unavailable");
	await expect.element(table.getByRole("row", { name: /eu-de-1/ })).toMatchTextContent("None");
});

test("the overview counts storage problems and links to them", async () => {
	await setup(storageApi(), "/system");
	await expect
		.element(page.getByRole("link", { name: "2 storage problems" }))
		.toHaveAttribute("href", "/system/storage");
});

test("the overview says nothing when there is no storage problem", async () => {
	const { api, queryClient } = await setup(storageApi([]), "/system");
	await expect.poll(() => api.requests(StorageAdminService, "listStorageProblems").length).toBeGreaterThan(0);
	await expect.poll(() => queryClient.isFetching()).toBe(0);
	await expect.element(page.getByRole("heading", { name: "Overview" })).toBeVisible();
	expect(page.getByRole("link", { name: /storage problem/ }).query()).toBeNull();
});

const warned = create(ClusterStorageSchema, {
	...healthyInit,
	clusterId: "cluster-2",
	clusterName: "eu-de-1",
	warnings: [
		{ type: ClusterStorageWarningType.OBJECT_STORE_DOWN, count: 1 },
		{ type: ClusterStorageWarningType.POOL_NEAR_FULL, count: 2 },
		{ type: ClusterStorageWarningType.BACKUPS_OFF, count: 1 },
	],
});

test("a cluster's warnings show on a phone, clusters with warnings first", async () => {
	await setup(storageApi([], [healthy, warned]));
	await page.viewport(390, 844);
	const rows = page.getByRole("table", { name: "Storage by cluster" }).getByRole("row");
	await expect.element(rows.nth(1)).toMatchTextContent(/eu-de-1.*Object store down.*2 pools nearly full.*Backups off/);
	await expect.element(rows.nth(2)).toMatchTextContent("us-ca-1");
});

test("a phone row says when the store's metrics are unavailable", async () => {
	await setup(
		storageApi([]).on(StorageAdminService, {
			listClusterStorage: () => ({ clusters: [healthy], objectStoreMetricsUnavailable: true }),
		}),
	);
	await page.viewport(390, 844);
	const row = page.getByRole("table", { name: "Storage by cluster" }).getByRole("row", { name: /us-ca-1/ });
	await expect.element(row).toMatchTextContent("Store metrics unavailable");
});

test("the overview names the cluster warnings when no volume has a problem", async () => {
	await setup(storageApi([], [warned]), "/system");
	await expect
		.element(page.getByRole("link", { name: "Object store down on 1 cluster" }))
		.toHaveAttribute("href", "/system/storage");
	await expect.element(page.getByRole("link", { name: "2 pools nearly full" })).toBeVisible();
});

test("the overview says which of its storage reads failed", async () => {
	const fail = () => {
		throw new ConnectError("down", Code.Unavailable);
	};
	await setup(storageApi().on(StorageAdminService, { listStorageProblems: fail, listClusterStorage: fail }), "/system");
	await expect.element(page.getByText("Couldn’t load storage problems")).toBeVisible();
	await expect.element(page.getByText("Couldn’t load cluster storage")).toBeVisible();
});

test("a cluster page whose storage read failed says so", async () => {
	await setup(
		clusterPageApi().on(StorageAdminService, {
			listClusterStorage: () => {
				throw new ConnectError("down", Code.Unavailable);
			},
		}),
		"/system/clusters/cluster-1",
	);
	await expect.element(page.getByText("Couldn’t load cluster storage")).toBeVisible();
});

test("the next page asks from the token, and an emptied page goes back to the first", async () => {
	const api = storageApi().on(StorageAdminService, {
		listStorageProblems: ({ pageToken }) =>
			pageToken === "" ? { problems: [lost], nextPageToken: "second" } : { problems: [] },
	});
	await setup(api);
	await page.getByRole("button", { name: "Next page" }).click();
	await expect
		.poll(() => api.requests(StorageAdminService, "listStorageProblems").map((r) => r.pageToken))
		.toContain("second");
	await expect.poll(() => location.search).not.toContain("pages");
	await expect.element(problems().getByRole("row", { name: /pgdata/ })).toBeVisible();
});

test("an opened problem stays open once it leaves the list, and says so", async () => {
	let solved = false;
	const api = storageApi().on(StorageAdminService, {
		listStorageProblems: () => ({ problems: solved ? [notReady] : [lost, notReady] }),
	});
	const { queryClient } = await setup(api);
	await problems()
		.getByRole("row", { name: /pgdata/ })
		.click();
	const drawer = page.getByRole("dialog");
	await expect.element(drawer).toBeVisible();
	solved = true;
	await queryClient.invalidateQueries();
	await expect.element(drawer.getByRole("status")).toMatchTextContent("solved or has moved");
	await expect.element(drawer).toMatchTextContent("pgdata");
});

test("a cluster filter that names no listed cluster shows its ID and clears", async () => {
	const { api } = await setup(storageApi(), "/system/storage?cluster=gone-1");
	await expect.element(page.getByRole("button", { name: "gone-1" })).toBeVisible();
	await page.getByRole("button", { name: "Clear cluster filter" }).click();
	await expect
		.poll(() => api.requests(StorageAdminService, "listStorageProblems").at(-1))
		.toMatchObject({ clusterId: "" });
});

test("a cluster with volumes off still shows the volumes it holds", async () => {
	await setup(
		clusterPageApi().on(StorageAdminService, {
			listClusterStorage: () => ({
				clusters: [create(ClusterStorageSchema, { ...healthyInit, volumesEnabled: false })],
			}),
		}),
		"/system/clusters/cluster-1",
	);
	await expect.element(page.getByRole("region", { name: "Storage" })).toMatchTextContent(/3 volumes.*42 GiB.*Off/);
});

test("the pools are paged", async () => {
	const many = Array.from({ length: 12 }, (_, i) => reported(`node-${i.toString()}`, 100n, 10n, 1n));
	await setup(clusterPageApi(many), "/system/clusters/cluster-1");
	const pools = page.getByRole("list", { name: "Server pools" }).getByRole("listitem");
	await expect.poll(() => pools.elements().length).toBe(10);
	await page.getByRole("region", { name: "Storage" }).getByRole("button", { name: "Next page" }).click();
	await expect.poll(() => pools.elements().length).toBe(2);
});

test("each cluster is counted on its own, and an out-of-date count shows its time", async () => {
	const lateAt = Date.parse("2027-01-15T11:50:00Z");
	const late = create(ClusterStorageSchema, {
		...healthyInit,
		clusterId: "cluster-2",
		clusterName: "eu-de-1",
		countedAt: timestampFromMs(lateAt),
		warnings: [{ type: ClusterStorageWarningType.COUNT_STALE, count: 1 }],
	});
	const uncounted = create(ClusterStorageSchema, {
		...healthyInit,
		clusterId: "cluster-3",
		clusterName: "ap-sg-1",
		countedAt: undefined,
	});
	await setup(storageApi([], [healthy, late, uncounted]));
	const table = page.getByRole("table", { name: "Storage by cluster" });
	await expect
		.element(table.getByRole("row", { name: /eu-de-1/ }))
		.toMatchTextContent(/Counts out of date.*Counted Jan 15, 11:50:00 UTC/);
	await expect.element(table.getByRole("row", { name: /ap-sg-1/ })).toMatchTextContent("—");
	await expect.element(table.getByRole("row", { name: /us-ca-1/ })).not.toMatchTextContent("Counted");
	const heading = page.getByRole("region", { name: "Clusters" }).getByRole("time").first();
	await expect.element(heading).toHaveAttribute("dateTime", new Date(lateAt).toISOString());
});

const GiB = 1024n ** 3n;

const reported = (server: string, size: bigint, promised: bigint, used: bigint) => ({
	pool: {
		server,
		name: "data/data_thinpool",
		sizeBytes: size * GiB,
		promisedBytes: promised * GiB,
		usedBytes: used * GiB,
		reserveBytes: 10n * GiB,
	},
});

function clusterPageApi(volumePools: MessageInitShape<typeof ClusterVolumePoolSchema>[] = []) {
	const cluster = create(ClusterSchema, {
		id: "cluster-1",
		name: "us-ca-1",
		region: "us-ca-1",
		role: ClusterRole.ALL,
		isActive: true,
	});
	return storageApi([lost, notReady], [create(ClusterStorageSchema, { ...healthyInit, volumePools })]).on(
		ClusterAdminService,
		{ listClusters: () => ({ clusters: [cluster] }) },
	);
}

test("the cluster page lists each server's pool and says in words which is in trouble", async () => {
	await setup(
		clusterPageApi([
			reported("fine", 100n, 50n, 20n),
			{ ...reported("filled", 100n, 95n, 85n), nearFull: true, overpromised: true },
			reported("unmade", 0n, 0n, 0n),
		]),
		"/system/clusters/cluster-1",
	);
	const pools = page.getByRole("list", { name: "Server pools" });
	const pool = (server: string) => pools.getByRole("listitem").filter({ hasText: server });
	await expect.element(pool("fine")).toMatchTextContent(/Size100 GiB.*Used20 GiB.*Reserved10 GiB/);
	expect(
		pool("fine")
			.getByText(/Nearly full|Promised into/)
			.query(),
	).toBeNull();
	await expect.element(pool("filled").getByText("Nearly full")).toBeVisible();
	await expect.element(pool("filled").getByText("Promised into the reserve")).toBeVisible();
	await expect.element(pool("unmade")).toMatchTextContent("No pool is reported");
});

test("a cluster without pools shows its totals and no pool rows", async () => {
	await setup(clusterPageApi(), "/system/clusters/cluster-1");
	await expect.element(page.getByRole("region", { name: "Storage" })).toMatchTextContent("3 volumes");
	expect(page.getByRole("list", { name: "Server pools" }).query()).toBeNull();
});
