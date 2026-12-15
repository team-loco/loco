import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EventAdminService } from "@gen/loco/admin/v1/event_pb";
import { ClusterAdminService, ClusterSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { EventSchema } from "@gen/loco/event/v1/event_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { renderConsole } from "../fixture";
import { systemApi } from "./system-fixture";

const clusterId = "00000000-0000-4000-8000-000000000001";

const events = [
	create(EventSchema, {
		id: "e-silent",
		type: "cluster.silent",
		title: "Cluster silent",
		severity: "warning",
		region: "us-ca-1",
		subjectType: "cluster",
		subjectId: clusterId,
		producer: { type: "scheduler" },
		occurredAt: timestampFromMs(Date.now() - 60_000),
	}),
	create(EventSchema, {
		id: "e-degraded",
		type: "resource.degraded",
		title: "Degraded in de-he-1",
		severity: "warning",
		region: "de-he-1",
		orgId: "org-1",
		orgName: "Acme",
		resourceName: "checkout",
		producer: { type: "agent", id: clusterId },
		occurredAt: timestampFromMs(Date.now() - 120_000),
	}),
	create(EventSchema, {
		id: "e-ready",
		type: "deployment.ready",
		title: "Deployment ready",
		severity: "normal",
		orgId: "org-2",
		orgName: "Globex",
		producer: { type: "api" },
		occurredAt: timestampFromMs(Date.now() - 180_000),
	}),
];

function activityApi(scope = Scope.READ) {
	return systemApi(scope)
		.on(ClusterAdminService, {
			listClusters: () => ({
				clusters: [create(ClusterSchema, { id: clusterId, name: "us-ca-1", region: "us-ca-1" })],
			}),
		})
		.on(EventAdminService, {
			listEvents: (request) => {
				const all = request.filter?.severities.length ? events.filter((e) => e.severity !== "normal") : events;
				if (request.pageToken === "") return { events: all.slice(0, 2), nextPageToken: all.length > 2 ? "next" : "" };
				return { events: all.slice(2) };
			},
		});
}

async function setup(api: ReturnType<typeof activityApi>, route: string) {
	await page.viewport(1280, 900);
	return await renderConsole(
		<Routes>
			<Route path="system" element={<h1>System</h1>} />
			<Route path="dashboard" element={<h1>Dashboard</h1>} />
		</Routes>,
		{ api, route },
	);
}

test("the top bar opens the system activity drawer with every event, newest first, and pages through them", async () => {
	const api = activityApi();
	await setup(api, "/system");
	await page.getByRole("button", { name: "System activity", exact: true }).click();
	const drawer = page.getByRole("dialog");
	const cards = drawer.getByRole("listitem");
	await expect.element(drawer.getByText("Cluster silent", { exact: true })).toBeVisible();
	await expect.element(cards.nth(0)).toMatchTextContent("Cluster silent");
	await expect.element(cards.nth(0)).toMatchTextContent(/Cluster\s*us-ca-1/);
	await expect.element(cards.nth(1)).toMatchTextContent("Degraded in de-he-1");
	await expect.element(cards.nth(1)).toMatchTextContent(/Organization\s*Acme/);
	await expect.element(cards.nth(1)).toMatchTextContent(/Resource\s*checkout/);
	await expect.element(cards.nth(1)).toMatchTextContent(/Region\s*de-he-1/);
	await expect.element(cards.nth(0)).not.toMatchTextContent("Resource");
	await expect.element(drawer.getByText("Deployment ready", { exact: true })).not.toBeInTheDocument();
	expect(api.requests(EventAdminService, "listEvents")[0]).toMatchObject({ orgId: "", installationOnly: false });
	await drawer.getByRole("button", { name: "Show more", exact: true }).click();
	await expect.element(drawer.getByText("Deployment ready", { exact: true })).toBeVisible();
	await expect.element(drawer.getByText(/Organization\s*Globex/)).toBeVisible();
	await expect
		.element(drawer.getByRole("link", { name: "Open us-ca-1" }).first())
		.toHaveAttribute("href", `/system/clusters/${clusterId}`);
});

test("an event whose cluster is not in the fleet list shows no Cluster chip and no link", async () => {
	const api = activityApi().on(ClusterAdminService, { listClusters: () => ({ clusters: [] }) });
	await setup(api, "/system?activity=");
	const drawer = page.getByRole("dialog");
	await expect.element(drawer.getByText("Cluster silent", { exact: true })).toBeVisible();
	await expect.element(drawer.getByText("Cluster", { exact: true })).not.toBeInTheDocument();
	await expect.element(drawer.getByRole("link")).not.toBeInTheDocument();
});

test("a failed event list shows an error with a retry, not the empty message", async () => {
	let failed = true;
	const api = activityApi().on(EventAdminService, {
		listEvents: () => {
			if (failed) throw new ConnectError("unavailable", Code.Unavailable);
			return { events };
		},
	});
	await setup(api, "/system?activity=");
	const drawer = page.getByRole("dialog");
	await expect.element(drawer.getByText("Nothing here yet.")).not.toBeVisible();
	failed = false;
	await drawer.getByRole("button", { name: "Retry" }).click();
	await expect.element(drawer.getByText("Cluster silent", { exact: true })).toBeVisible();
});

test("the Warnings level asks the API for warnings and errors only", async () => {
	const api = activityApi();
	await setup(api, "/system?activity=");
	const drawer = page.getByRole("dialog");
	await drawer.getByRole("button", { name: "Warnings", exact: true }).click();
	await expect.element(drawer.getByText("Degraded in de-he-1", { exact: true })).toBeVisible();
	await expect.element(drawer.getByText("Deployment ready", { exact: true })).not.toBeInTheDocument();
	expect(api.requests(EventAdminService, "listEvents").at(-1)?.filter?.severities).toEqual(["warning", "error"]);
});

test("closing the drawer clears its address parameters and no event is read before it opens", async () => {
	const api = activityApi();
	await setup(api, "/system");
	await expect.element(page.getByRole("button", { name: "System activity", exact: true })).toBeVisible();
	expect(api.requests(EventAdminService, "listEvents")).toHaveLength(0);
	expect(api.requests(ClusterAdminService, "listClusters")).toHaveLength(0);
	await page.getByRole("button", { name: "System activity", exact: true }).click();
	await expect.element(page.getByRole("dialog")).toBeVisible();
	await page.getByRole("button", { name: "Close system activity", exact: true }).click();
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
	expect(location.search).toBe("");
});

test("outside the System area the top bar has no system activity button", async () => {
	await setup(activityApi(), "/dashboard");
	await expect.element(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "System activity", exact: true })).not.toBeInTheDocument();
});
