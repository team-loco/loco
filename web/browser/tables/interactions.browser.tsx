import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Audit } from "@/pages/Audit";
import { Dashboard } from "@/pages/Dashboard";
import { Observability } from "@/pages/Observability";
import { Organizations } from "@/pages/Organizations";
import { Resource } from "@/pages/Resource";
import { Resources } from "@/pages/Resources";
import { Settings } from "@/pages/Settings";
import { Team } from "@/pages/Team";
import { Tokens } from "@/pages/Tokens";
import { Webhooks } from "@/pages/Webhooks";
import { ObservabilityService, LogLevel } from "@gen/loco/observability/v1/observability_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { renderConsole } from "../fixture";
import { renderTraces, traceApi, stamp } from "../observability/trace-fixture";
import { base, longName, tableApi } from "./table-fixture";

const views = {
	resources: {
		route: `${base}/resources?env=production`,
		table: "Resources",
		ready: longName,
		keyboard: "Deployed",
		drag: "Region",
		key: "ArrowRight",
	},
	dashboard: {
		route: `${base}?env=production`,
		table: "Services",
		ready: longName,
		keyboard: "Deployed",
		drag: "Region",
		key: "ArrowRight",
	},
	recent: {
		route: `${base}?env=production`,
		table: "Deployments",
		ready: longName,
		keyboard: "Deployed by",
		drag: "Region",
		key: "ArrowLeft",
	},
	history: {
		route: `${base}/resource/res-1?env=production`,
		table: "Deployments",
		ready: "Running",
		keyboard: "Deployed by",
		drag: "Status",
		key: "ArrowRight",
		noninteractive: true,
	},
	builds: {
		route: `${base}/resource/res-1?env=production`,
		table: "Builds",
		ready: "Olivia Owner",
		keyboard: "Started by",
		drag: "Status",
		key: "ArrowLeft",
	},
	audit: {
		route: "/org/org-1/audit",
		table: "Audit events",
		ready: "Application operator",
		keyboard: "Time",
		drag: "Actor",
		key: "ArrowRight",
	},
	organizations: {
		route: "/organizations",
		table: "Organizations",
		ready: "beta",
		keyboard: "Your role",
		drag: "Created",
		key: "ArrowRight",
	},
	workspaces: {
		route: `${base}/settings?scope=org`,
		table: "Workspaces",
		ready: "sibling",
		keyboard: "Resources",
		drag: "Name",
		key: "ArrowRight",
	},
	environments: {
		route: `${base}/settings?scope=workspace`,
		table: "Environments",
		ready: "Staging EU West",
		keyboard: "Description",
		drag: "Name",
		key: "ArrowRight",
		noninteractive: true,
	},
	retention: {
		route: `${base}/settings?scope=workspace`,
		table: "Data retention",
		ready: "Traces",
		keyboard: "Organization limit",
		drag: "Signal",
		key: "ArrowRight",
		noninteractive: true,
	},
	team: {
		route: "/org/org-1/team",
		table: "People",
		ready: "Max Member",
		keyboard: "Last active",
		drag: "Role",
		key: "ArrowRight",
		noninteractive: true,
	},
	tokens: {
		route: "/tokens?owner=org",
		table: "Tokens",
		ready: "ci-deploy",
		keyboard: "Last used",
		drag: "Created by",
		key: "ArrowRight",
	},
	webhooks: {
		route: `${base}/webhooks`,
		table: "Webhooks",
		ready: "hooks.invalid",
		keyboard: "Events",
		drag: "Created",
		key: "ArrowRight",
	},
} as const;
type View = keyof typeof views;
const tableFor = (view: View) => page.getByRole("table", { name: views[view].table, exact: true });
const width = (table: ReturnType<typeof page.getByRole>, label: string) =>
	table.getByRole("columnheader", { name: label, exact: true }).element().getBoundingClientRect().width;

async function setup(view: View, shared = views[view].route as string, screen = { width: 1280, height: 900 }) {
	await page.viewport(screen.width, screen.height);
	localStorage.setItem("loco:active-org:v1", "org-1");
	localStorage.setItem("loco:active-workspace:v1", "wks-1");
	let path = "/org/:orgId/wks/:workspaceId/*";
	let ui = (
		<Routes>
			<Route index element={<Dashboard />} />
			<Route path="resources" element={<Resources />} />
			<Route path="observability" element={<Observability />} />
			<Route path="resource/:resourceId" element={<Resource />} />
			<Route path="settings" element={<Settings />} />
			<Route path="webhooks" element={<Webhooks />} />
		</Routes>
	);
	if (view === "team" || view === "audit") {
		path = "/org/:orgId/*";
		ui = (
			<Routes>
				<Route path="team" element={<Team />} />
				<Route path="audit" element={<Audit />} />
			</Routes>
		);
	}
	if (view === "tokens" || view === "organizations") {
		path = "/*";
		ui = (
			<Routes>
				<Route path="tokens" element={<Tokens />} />
				<Route path="organizations" element={<Organizations />} />
			</Routes>
		);
	}
	const result = await renderConsole(ui, { api: tableApi(), route: shared, path });
	if (view === "builds") await page.getByRole("tab", { name: /^Builds/ }).click();
	await expect.element(tableFor(view).getByRole("row").filter({ hasText: views[view].ready }).first()).toBeVisible();
	return result;
}

test("workspace observability and resource pages share the same content edges", async () => {
	const { api, router } = await setup("resources");
	api.on(ObservabilityService, { listTraces: () => ({}), queryTraceBuckets: () => ({}) });
	await page.viewport(1800, 900);
	const edges = (title: RegExp) => {
		const header = page.getByRole("heading", { level: 1, name: title }).element().parentElement!;
		const { left, right } = header.getBoundingClientRect();
		return [left, right];
	};
	const resourceEdges = edges(/^Resources/);
	await router.navigate(`${base}/observability?view=traces&env=production`);
	await expect.element(page.getByRole("heading", { name: "Traces", level: 1 })).toBeVisible();
	expect(edges(/^Traces$/)).toEqual(resourceEdges);
});

async function dragColumn(table: ReturnType<typeof page.getByRole>, label: string, dx: number) {
	const handle = table.getByRole("separator", { name: `Resize ${label}`, exact: true });
	handle.element().scrollIntoView({ block: "nearest", inline: "center", behavior: "instant" });
	await handle.hover();
	const bounds = handle.element().getBoundingClientRect();
	const head = table.getByRole("columnheader", { name: label, exact: true }).element().getBoundingClientRect();
	const x = bounds.x + bounds.width / 2;
	const y = bounds.y + bounds.height / 2;
	const delta = x < head.x + head.width / 2 ? -dx : dx;
	const before = width(table, label);
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: { x, y } }, { coords: { x: x + delta, y } }]);
	await expect.poll(() => width(table, label)).toBeCloseTo(before + dx, 0);
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.poll(() => width(table, label)).toBeCloseTo(before + dx, 0);
}

async function moveColumn(table: ReturnType<typeof page.getByRole>, from: string, to: string) {
	const box = (name: string) =>
		table.getByRole("columnheader", { name, exact: true }).element().getBoundingClientRect();
	const source = box(from);
	const target = box(to);
	const y = source.y + source.height / 2;
	const x = source.x + source.width / 2;
	const end = target.x + target.width / 2;
	await userEvent.pointer([
		{ keys: "[MouseLeft>]", coords: { x, y } },
		{ coords: { x: x + Math.sign(end - x) * 8, y } },
		{ coords: { x: end, y } },
		{ keys: "[/MouseLeft]" },
	]);
}

async function resizeAndRemount<T>(
	table: ReturnType<typeof page.getByRole>,
	column: string,
	key: "ArrowLeft" | "ArrowRight",
	dragged: string | null,
	remount: () => Promise<T>,
) {
	const before = width(table, column);
	table
		.getByRole("separator", { name: `Resize ${column}`, exact: true })
		.element()
		.focus();
	await userEvent.keyboard(`{${key}}{${key}}`);
	const expected = before + (key === "ArrowRight" ? 32 : -32);
	await expect.poll(() => width(table, column)).toBeCloseTo(expected, 0);
	const widths: [string, number][] = [[column, expected]];
	if (dragged !== null) {
		await dragColumn(table, dragged, 40);
		widths.push([dragged, width(table, dragged)]);
	}
	const restored = await remount();
	for (const [label, value] of widths) await expect.poll(() => width(table, label)).toBeCloseTo(value, 0);
	return restored;
}

test("the pinned column's handle stops at half a narrow table", async () => {
	await setup("resources", views.resources.route, { width: 390, height: 844 });
	const handle = tableFor("resources").getByRole("separator").first();
	const header = handle.element().closest("th")!;
	const box = handle.element().closest('[data-slot="data-table"]')!;
	const overHalf = (px: number) => px - Math.round(box.clientWidth / 2);
	const reported = (name: string) => Number(handle.element().getAttribute(name));
	await expect.poll(() => overHalf(reported("aria-valuemax"))).toBe(0);
	handle.element().focus();
	await userEvent.keyboard("{ArrowRight}".repeat(20));
	await expect.poll(() => overHalf(header.offsetWidth)).toBe(0);
	await expect.poll(() => overHalf(reported("aria-valuenow"))).toBe(0);
	await userEvent.keyboard("{ArrowLeft}");
	await expect.poll(() => overHalf(header.offsetWidth)).toBe(-16);
});

for (const view of Object.keys(views) as View[]) {
	test(`${view}: each resize handle reports its column's drawn width within its bounds`, async () => {
		await setup(view);
		const table = tableFor(view);
		for (const handle of table.getByRole("separator").elements()) {
			const header = handle.closest("th")!;
			await expect.poll(() => Number(handle.getAttribute("aria-valuenow"))).toBe(header.offsetWidth);
			expect(Number(handle.getAttribute("aria-valuemax"))).toBeGreaterThanOrEqual(header.offsetWidth);
			expect(Number(handle.getAttribute("aria-valuemin"))).toBeLessThanOrEqual(header.offsetWidth);
		}
	});

	test(`${view}: keyboard and pointer resizing survive remount on the real page`, async () => {
		const rendered = await setup(view);
		const table = tableFor(view);
		const spec = views[view];
		if ("noninteractive" in spec)
			expect(table.element().querySelectorAll("tbody tr[data-interactive]")).toHaveLength(0);
		if (!["resources", "dashboard", "recent", "workspaces", "organizations"].includes(view))
			expect(table.element().querySelectorAll('[data-slot="nav-arrow"]')).toHaveLength(0);
		await resizeAndRemount(table, spec.keyboard, spec.key, spec.drag, async () => {
			const shared = rendered.router.state.location.pathname + rendered.router.state.location.search;
			await rendered.unmount();
			return await setup(view, shared);
		});
	});
}

async function rowMenu(table: ReturnType<typeof page.getByRole>, name: string, location: () => string) {
	const before = location();
	await table.getByRole("button", { name: `Actions for ${name}`, exact: true }).click();
	await expect.element(page.getByRole("menu")).toBeVisible();
	expect(location()).toBe(before);
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
}

async function onTop(locator: ReturnType<typeof page.getByRole>) {
	locator.element().scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
	await expect
		.poll(() => {
			const node = locator.element();
			const box = node.getBoundingClientRect();
			const bounds = node.closest('[data-slot="data-table"]')!.getBoundingClientRect();
			return (
				box.left >= bounds.left &&
				box.right <= bounds.right &&
				node.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2))
			);
		})
		.toBe(true);
}

test("resource columns, creators and pinned controls remain reachable while the table scrolls and its row navigates", async () => {
	const { router } = await setup("resources");
	const table = tableFor("resources");
	await expect.element(table.getByRole("columnheader", { name: "Status", exact: true })).toBeVisible();
	await expect.element(table.getByRole("checkbox")).not.toBeInTheDocument();
	const long = table.getByRole("link", { name: longName, exact: true });
	if (long.element().scrollWidth > long.element().clientWidth) {
		await long.hover();
		await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(longName);
	}
	await table.getByRole("link", { name: "api", exact: true }).hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')).toBeNull();
	await rowMenu(table, "api", () => router.state.location.pathname + router.state.location.search);
	const columns = table.getByRole("button", { name: "Add a column", exact: true });
	columns.element().focus({ preventScroll: true });
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByRole("option", { name: "Created", exact: true })).toBeVisible();
	for (const item of page.getByRole("option").elements())
		if (item.getAttribute("aria-selected") !== "true") await page.elementLocator(item).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(table.getByRole("columnheader", { name: "Image", exact: true })).toBeVisible();
	const row = table.getByRole("row").filter({ hasText: "api" }).first();
	await expect.element(row.getByText("Olivia Owner", { exact: true })).toBeVisible();
	const scroller = table.element().parentElement!;
	expect(scroller.scrollWidth).toBeGreaterThan(scroller.clientWidth);
	expect(scroller.scrollLeft).toBe(0);
	const actions = row.getByRole("button", { name: "Actions for api", exact: true });
	await onTop(columns);
	await onTop(actions);
	await userEvent.wheel(row.getByRole("cell").nth(2), { delta: { x: 300, y: 0 } });
	await expect.poll(() => scroller.scrollLeft).toBeGreaterThan(0);
	await onTop(columns);
	await onTop(actions);
	await columns.click();
	await expect.element(page.getByRole("option", { name: "Image", exact: true })).toBeVisible();
	await expect
		.element(page.getByRole("option", { name: "Est. cost", exact: true }))
		.toHaveAttribute("aria-selected", "true");
	await userEvent.keyboard("{Escape}");
	await row.getByRole("cell").nth(4).click();
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resource/res-1`);
});

for (const view of [
	"dashboard",
	"recent",
	"audit",
	"organizations",
	"workspaces",
	"builds",
	"tokens",
	"webhooks",
] as const)
	test(`${view}: the row opens its own destination`, async () => {
		const { router } = await setup(view);
		const table = tableFor(view);
		if (view === "organizations")
			await rowMenu(
				table,
				"beta",
				() => router.state.location.pathname + router.state.location.search + router.state.location.hash,
			);
		if (view === "audit") {
			expect(table.element().querySelector("tbody tr[data-group]")?.textContent).toBe("Today");
			await page.elementLocator(table.element().querySelector("tbody tr[data-interactive] td:nth-child(2)")!).click();
			await expect.element(page.getByRole("dialog")).toBeVisible();
		} else if (view === "builds") {
			await page.elementLocator(table.element().querySelector("tbody tr[data-interactive] td:nth-child(5)")!).click();
			await expect.element(table.getByRole("button", { name: /^Hide build/ })).toBeVisible();
		} else if (view === "tokens") {
			await page.elementLocator(table.element().querySelector("tbody tr[data-interactive] td:nth-child(2)")!).click();
			const details = page.getByRole("dialog", { name: "Token details", exact: true });
			await expect.element(details.getByLabelText("Name", { exact: true })).toHaveAttribute("readonly", "");
			await userEvent.keyboard("{Escape}");
			await expect.element(details).not.toBeInTheDocument();
		} else if (view === "webhooks") {
			await page.elementLocator(table.element().querySelector("tbody tr[data-interactive] td:nth-child(3)")!).click();
			await expect.element(page.getByRole("dialog", { name: "hooks.invalid", exact: true })).toBeVisible();
		} else {
			const before = router.state.location.pathname;
			let match = "api";
			if (view === "workspaces") match = "sibling";
			if (view === "organizations") match = "beta";
			await table.getByRole("row").filter({ hasText: match }).first().getByRole("cell").nth(2).click();
			await expect.poll(() => router.state.location.pathname).not.toBe(before);
			if (view === "workspaces") expect(router.state.location.pathname).toBe("/org/org-1/wks/wks-sibling/settings");
			if (view === "dashboard" || view === "recent")
				expect(router.state.location.pathname).toBe(`${base}/resource/res-1`);
		}
	});

test("the builds table keeps its expand column first", async () => {
	await setup("builds");
	const table = tableFor("builds");
	const labels = () =>
		table
			.getByRole("columnheader")
			.elements()
			.map((node) => node.getAttribute("aria-label"));
	await expect.poll(() => labels()[0]).toBe("Details");
	await moveColumn(table, "Details", "Status");
	expect(labels()[0]).toBe("Details");
	await moveColumn(table, "Status", "Details");
	expect(labels()[0]).toBe("Details");
});

test("a saved order that moved the expand column still shows it first", async () => {
	localStorage.setItem("loco-layout", JSON.stringify({ "table.builds.order": ["status", "toggle", "build"] }));
	await setup("builds");
	await expect
		.poll(() => tableFor("builds").getByRole("columnheader").elements()[0]?.getAttribute("aria-label"))
		.toBe("Details");
});

test("Limits keeps its history group, has no row navigation and restores the In use column width", async () => {
	const result = await setup("workspaces");
	const table = page.getByRole("table", { name: "Limits", exact: true });
	await expect.element(table.getByRole("row").filter({ hasText: "Build images" })).toBeVisible();
	expect(table.element().querySelector("tbody tr[data-group]")?.textContent).toBe("History kept");
	expect(table.element().querySelectorAll("tbody tr[data-interactive]")).toHaveLength(0);
	await resizeAndRemount(table, "In use", "ArrowRight", null, async () => {
		await result.unmount();
		return await setup("workspaces");
	});
});

const logColumns = "level,resource,replica,region,method,path,status,duration,trace";
function logsApi() {
	const { api } = traceApi();
	api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: Array.from({ length: 6 }, (_, i) => ({
				timestamp: stamp(-i * 7000),
				level: LogLevel.INFO,
				body: `Served checkout request ${i} ${"with a long message ".repeat(6)}`,
				resourceId: "res-1",
				resourceAttributes: { "service.name": longName, "cloud.region": "us-va-1" },
				logAttributes: {
					"http.request.method": "GET",
					"url.path": `/api/checkout/payments/reconciliation/${"x".repeat(40)}`,
					"http.response.status_code": "200",
					duration_ms: "12",
				},
			})),
		}),
		queryLogBuckets: () => ({ buckets: [] }),
	});
	return api;
}

test("log columns resize, shrink, reorder, scroll and open the clicked line", async () => {
	await page.viewport(900, 900);
	const result = await renderTraces(logsApi(), `&view=logs&live=0&cols=${logColumns}`);
	const table = page.getByRole("table", { name: "Log lines", exact: true });
	await expect.element(table.getByRole("row").filter({ hasText: "Served checkout request 0" })).toBeVisible();
	const reopened = await resizeAndRemount(table, "Time", "ArrowRight", "Resource", async () => {
		const widths = () => new URLSearchParams(result.router.state.location.search).get("widths")?.split(",");
		await expect.poll(widths).toContain(`time:${Math.round(width(table, "Time"))}`);
		await expect.poll(widths).toContain(`resource:${Math.round(width(table, "Resource"))}`);
		const shared = result.router.state.location.search;
		await result.unmount();
		return await renderTraces(logsApi(), shared);
	});
	await dragColumn(table, "Message", -120);
	const headers = () =>
		[...table.element().querySelectorAll("[role=columnheader]")].map((head) => head.getAttribute("aria-label"));
	table.element().parentElement!.scrollLeft = 0;
	await moveColumn(table, "Region", "Resource");
	await expect.poll(() => headers().slice(0, 4)).toEqual(["Time", "Level", "Region", "Resource"]);
	await moveColumn(table, "Time", "Level");
	await expect.poll(() => headers().slice(0, 2)).toEqual(["Level", "Time"]);
	table.element().parentElement!.scrollLeft = 100;
	await moveColumn(table, "Replica", "Level");
	await expect.poll(() => headers()[0]).toBe("Replica");
	expect(headers().at(-1)).toBe("Actions");
	expect(new URLSearchParams(reopened.router.state.location.search).get("sort")).toBeNull();
	const scroller = table.element().parentElement!;
	expect(scroller.scrollWidth).toBeGreaterThan(scroller.clientWidth);
	await userEvent.wheel(table.getByRole("cell").nth(3), { delta: { x: 300, y: 0 } });
	await expect.poll(() => scroller.scrollLeft).toBeGreaterThan(0);
	await onTop(table.getByRole("button", { name: "Add a column", exact: true }));
	expect(table.element().querySelectorAll('[data-slot="nav-arrow"]')).toHaveLength(0);
	await table.getByRole("row").filter({ hasText: "Served checkout request 1" }).getByRole("cell").nth(2).click();
	await expect.element(page.getByRole("dialog")).toMatchTextContent("Served checkout request 1");
});

test("trace rows restore mouse focus without a ring, resize in the URL and open with Enter", async () => {
	await page.viewport(1280, 900);
	const { api } = traceApi();
	const result = await renderTraces(api);
	const table = page.getByRole("table", { name: "Traces", exact: true });
	const row = table.getByRole("row", { name: "Open trace GET /api/products", exact: true });
	await row.getByRole("cell").nth(2).click();
	const dialog = page.getByRole("dialog");
	await dialog.getByRole("button", { name: "Close", exact: true }).click();
	await expect.element(row).toHaveFocus();
	expect(table.element().querySelectorAll('[data-slot="nav-arrow"]')).toHaveLength(0);
	expect(row.element().matches(":focus-visible")).toBe(false);
	const reopened = await resizeAndRemount(table, "Time", "ArrowLeft", "Root span", async () => {
		const widths = () => new URLSearchParams(result.router.state.location.search).get("widths")?.split(",");
		await expect.poll(widths).toContain(`when:${Math.round(width(table, "Time"))}`);
		await expect.poll(widths).toContain(`span:${Math.round(width(table, "Root span"))}`);
		const shared = result.router.state.location.search;
		await result.unmount();
		return await renderTraces(traceApi().api, shared);
	});
	await dragColumn(table, "Root span", -120);
	row.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect
		.poll(() => reopened.router.state.location.search)
		.toContain(`trace=${(101).toString(16).padStart(32, "0")}`);
});

test("event columns resize and its row opens the matching detail", async () => {
	await page.viewport(1280, 900);
	const { api } = traceApi();
	api.on(EventService, {
		listEvents: () => ({
			totalCount: 1,
			events: [
				{
					id: "event-1",
					seq: 1n,
					type: "resource.degraded",
					title: "Degraded in us-ca-1",
					message: "Back-off restarting app",
					resourceId: "res-1",
					environmentId: "env-production",
					severity: "warning",
					occurredAt: stamp(0),
				},
			],
		}),
	});
	const result = await renderTraces(api, "&view=events&live=0");
	const table = page.getByRole("table", { name: "Events", exact: true });
	await expect.element(table.getByRole("row", { name: "Degraded in us-ca-1", exact: true })).toBeVisible();
	expect(table.element().querySelectorAll('[data-slot="nav-arrow"]')).toHaveLength(0);
	await resizeAndRemount(table, "Time", "ArrowRight", "Resource", async () => {
		const shared = result.router.state.location.search;
		await result.unmount();
		return await renderTraces(api, shared);
	});
	await table.getByRole("row", { name: "Degraded in us-ca-1", exact: true }).getByRole("cell").nth(2).click();
	await expect.element(page.getByRole("dialog", { name: "Degraded in us-ca-1", exact: true })).toBeVisible();
});

for (const view of ["dashboard", "resources"] as const) {
	test(`${view}: the column picker hides and restores a column without navigating`, async () => {
		const { router } = await setup(view);
		await page.viewport(390, 844);
		const table = tableFor(view);
		const picker = table.getByRole("button", { name: "Add a column", exact: true });
		const label = "Version";
		const location = router.state.location.pathname;
		await onTop(picker);
		await picker.click();
		await expect.element(page.getByRole("option", { name: "Resource", exact: true })).not.toBeInTheDocument();
		await page.getByRole("option", { name: label, exact: true }).click();
		await userEvent.keyboard("{Escape}");
		await expect.element(table.getByRole("columnheader", { name: label, exact: true })).not.toBeInTheDocument();
		await picker.click();
		await page.getByRole("option", { name: label, exact: true }).click();
		await userEvent.keyboard("{Escape}");
		await expect.element(table.getByRole("columnheader", { name: label, exact: true })).toBeInTheDocument();
		expect(router.state.location.pathname).toBe(location);
		expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(window.innerWidth);
	});
}

for (const view of (Object.keys(views) as View[]).filter(
	(candidate) => candidate !== "audit" && candidate !== "workspaces",
)) {
	test(`${view}: the shared column picker keeps a column choice after remount`, async () => {
		let rendered = await setup(view);
		let label = views[view].keyboard as string;
		if (view === "resources" || view === "dashboard") label = "Version";
		if (view === "builds") label = "Time";
		const picker = () => tableFor(view).getByRole("button", { name: "Add a column", exact: true });
		await expect.element(picker()).toBeVisible();
		await picker().click();
		const identity: Record<View, string> = {
			resources: "Resource",
			dashboard: "Resource",
			recent: "Resource",
			history: "Deployment ID",
			builds: "Build",
			organizations: "Organization",
			workspaces: "Name",
			environments: "Name",
			retention: "Signal",
			audit: "Event",
			team: "Person",
			tokens: "Token",
			webhooks: "Endpoint",
		};
		await expect.element(page.getByRole("option", { name: identity[view], exact: true })).not.toBeInTheDocument();
		await expect.element(page.getByRole("option", { name: "Actions", exact: true })).not.toBeInTheDocument();
		await expect.element(page.getByRole("option", { name: "", exact: true })).not.toBeInTheDocument();
		await page.getByRole("option", { name: label, exact: true }).click();
		await userEvent.keyboard("{Escape}");
		await expect
			.element(tableFor(view).getByRole("columnheader", { name: label, exact: true }))
			.not.toBeInTheDocument();
		const shared = rendered.router.state.location.pathname + rendered.router.state.location.search;
		await rendered.unmount();
		rendered = await setup(view, shared);
		await expect
			.element(tableFor(view).getByRole("columnheader", { name: label, exact: true }))
			.not.toBeInTheDocument();
		await picker().click();
		await page.getByRole("option", { name: label, exact: true }).click();
		await userEvent.keyboard("{Escape}");
		await expect.element(tableFor(view).getByRole("columnheader", { name: label, exact: true })).toBeVisible();
	});
}

test("fixed identities and actions stay available when saved choices hide them", async () => {
	localStorage.setItem(
		"loco-layout",
		JSON.stringify({ "table.environments.columns": { name: false, actions: false } }),
	);
	await setup("environments");
	const table = tableFor("environments");
	await expect.element(table.getByRole("columnheader", { name: "Name", exact: true })).toBeVisible();
	await expect.element(table.getByRole("button", { name: "Edit Staging EU West", exact: true })).toBeVisible();
	await expect.element(table.getByRole("button", { name: "Add a column", exact: true })).toBeVisible();
});
