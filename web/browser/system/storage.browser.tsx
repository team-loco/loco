import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	ClusterStorageSchema,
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

const healthyInit = {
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
	return systemApi()
		.on(ClusterAdminService, { listClusters: () => ({ clusters: [] }) })
		.on(StorageAdminService, {
			listClusterStorage: () => ({ clusters, volumePoolAlertPercent: 80, objectStoreAlertPercent: 80 }),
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
	await expect.element(page.getByText("No storage problems")).toBeVisible();
});

test("a list that failed to load does not say there is no problem", async () => {
	const api = storageApi().on(StorageAdminService, {
		listStorageProblems: () => {
			throw new ConnectError("boom", Code.Internal);
		},
	});
	await setup(api);
	await expect.element(page.getByText("Couldn’t load the storage problems")).toBeVisible();
	expect(page.getByText("No storage problems").query()).toBeNull();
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

test("a full object store shows what it uses and its offline disks", async () => {
	const full = create(ClusterStorageSchema, {
		...healthyInit,
		objectStore: { sizeBytes: 10n * 1024n ** 3n, usedBytes: 9n * 1024n ** 3n, offlineDiskCount: 2 },
	});
	await setup(storageApi([], [full]));
	const row = page.getByRole("table", { name: "Storage by cluster" }).getByRole("row", { name: /us-ca-1/ });
	await expect.element(row).toMatchTextContent(/9 GiB of 10 GiB used.*Nearly full.*2 disks offline/);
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
	const { api } = await setup(storageApi([]), "/system");
	await expect.poll(() => api.requests(StorageAdminService, "listStorageProblems").length).toBeGreaterThan(0);
	await expect.element(page.getByRole("heading", { name: "Overview" })).toBeVisible();
	expect(page.getByRole("link", { name: /storage problem/ }).query()).toBeNull();
});

const GiB = 1024n ** 3n;

function clusterPageApi(
	volumePools: { server: string; sizeBytes: bigint; promisedBytes: bigint; usedBytes: bigint }[],
) {
	const cluster = create(ClusterSchema, {
		id: "cluster-1",
		name: "us-ca-1",
		region: "us-ca-1",
		role: ClusterRole.ALL,
		isActive: true,
		volumePools: volumePools.map((pool) => ({ ...pool, name: "data/data_thinpool", reserveBytes: 10n * GiB })),
	});
	return storageApi().on(ClusterAdminService, { listClusters: () => ({ clusters: [cluster] }) });
}

test("the cluster page lists each server's pool and says in words which is in trouble", async () => {
	await setup(
		clusterPageApi([
			{ server: "fine", sizeBytes: 100n * GiB, promisedBytes: 50n * GiB, usedBytes: 20n * GiB },
			{ server: "filled", sizeBytes: 100n * GiB, promisedBytes: 150n * GiB, usedBytes: 85n * GiB },
			{ server: "unmade", sizeBytes: 0n, promisedBytes: 0n, usedBytes: 0n },
		]),
		"/system/clusters/cluster-1",
	);
	const pools = page.getByRole("list", { name: "Server pools" });
	const pool = (server: string) => pools.getByRole("listitem").filter({ hasText: server });
	await expect.element(pool("fine")).toMatchTextContent(/Size100 GiB.*Used20 GiB.*Reserved10 GiB/);
	expect(
		pool("fine")
			.getByText(/Nearly full|More promised/)
			.query(),
	).toBeNull();
	await expect.element(pool("filled").getByText("Nearly full")).toBeVisible();
	await expect.element(pool("filled").getByText("More promised than it holds")).toBeVisible();
	await expect.element(pool("unmade")).toMatchTextContent("The pool hasn’t been made.");
});

test("a cluster without pools shows its totals and no pool rows", async () => {
	await setup(clusterPageApi([]), "/system/clusters/cluster-1");
	await expect.element(page.getByRole("region", { name: "Storage" })).toMatchTextContent("3 volumes");
	expect(page.getByRole("list", { name: "Server pools" }).query()).toBeNull();
});
