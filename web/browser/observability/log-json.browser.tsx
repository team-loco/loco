import { LogDetailView } from "@gen/loco/user/v1/preferences_pb";
import { ObservabilityAdminService as ObservabilityService } from "@gen/loco/admin/v1/observability_pb";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { LogEntrySchema, LogLevel } from "@gen/loco/observability/v1/observability_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Toaster } from "@/components/design/Sonner";
import { ThemeContext } from "@/lib/theme-context";
import { SystemObservability } from "@/pages/system/Observability";
import { FakeApi, renderApp, SignedInPreferences, staticTheme } from "../fixture";

const request = '{"entity":null,"path":"/ListOrgs","id":9007199254740993}';
const lines = () => page.getByRole("table", { name: "Log lines", exact: true });
const detail = () => page.getByRole("dialog");
const code = () => detail().getByRole("code").last();

const now = Date.now();

async function setup(
	route = "/system/logs?live=0",
	extraAttributes: Record<string, string> = {},
	account?: FakeApi["preferences"]["account"],
) {
	const entries = (
		[
			["handled request", request],
			["plain text log", "GET /healthz"],
			["malformed JSON log", '{"path":'],
		] as const
	).map(([body, value], i) =>
		create(LogEntrySchema, {
			timestamp: timestampFromMs(now - (i + 1) * 1000),
			level: LogLevel.INFO,
			body,
			resourceAttributes: { "service.name": "loco-api" },
			logAttributes: {
				request: value,
				time: "UTC",
				"attribute:time": "distinct",
				"table-controls": "safe",
				...extraAttributes,
			},
		}),
	);
	entries.push(
		...["stdout-collector", "application-sdk"].map((scopeName) =>
			create(LogEntrySchema, {
				timestamp: timestampFromMs(now),
				level: LogLevel.INFO,
				body: "request completed",
				resourceAttributes: { "service.name": "loco-api" },
				scopeName,
				scopeVersion: "1.0",
			}),
		),
	);
	const api = new FakeApi()
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(ConfigService, { getConfig: () => ({ systemRetentionDays: 7 }) })
		.on(ClusterAdminService, { listClusters: () => ({ clusters: [] }) })
		.on(ObservabilityService, { queryLogs: () => ({ entries }), queryLogBuckets: () => ({ buckets: [] }) });
	Object.assign(api.preferences.account, account);
	const rendered = await renderApp(
		<ThemeContext value={staticTheme}>
			<SignedInPreferences>
				<SystemObservability view="logs" />
				<Toaster />
			</SignedInPreferences>
		</ThemeContext>,
		{ api, route },
	);
	return { ...rendered, api };
}

async function openLog(body = "handled request") {
	await lines().getByRole("row").filter({ hasText: body }).click();
	await detail().getByRole("button", { name: "JSON", exact: true }).click();
}

test("Source column survives remount, distinguishes identical messages and shows missing values", async () => {
	const { router, unmount } = await setup();
	const header = () => lines().getByRole("columnheader", { name: /^Source\b/ });
	await expect.element(lines().getByRole("row").filter({ hasText: "request completed" })).toHaveLength(2);
	await expect.element(header()).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	const toggle = page.getByRole("option", { name: "Source", exact: true });
	await expect.element(toggle).toHaveAttribute("aria-selected", "false");
	await toggle.click();
	await userEvent.keyboard("{Escape}");
	await expect.element(header()).toBeVisible();
	const shared = router.state.location.pathname + router.state.location.search;
	await unmount();
	await setup(shared);
	await expect.element(header()).toBeVisible();
	for (const source of ["stdout-collector", "application-sdk"])
		await expect.element(lines().getByRole("row").filter({ hasText: source })).toMatchTextContent("request completed");
	const index = lines()
		.getByRole("columnheader")
		.elements()
		.findIndex((node) => node.textContent === "Source");
	expect(index).toBeGreaterThanOrEqual(0);
	await expect
		.element(lines().getByRole("row").filter({ hasText: "plain text log" }).getByRole("cell").nth(index))
		.toHaveTextContent("—");
	await page.getByRole("button", { name: "Remove column Source", exact: true }).click();
	await expect.element(header()).not.toBeInTheDocument();
	await expect.element(lines().getByRole("row").filter({ hasText: "request completed" })).toHaveLength(2);
});

test("parsed JSON preserves large integers, copies both forms and restores the preference on remount", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const { api, router, unmount } = await setup();
	await openLog();
	const toggle = () => detail().getByRole("button", { name: "Parsed JSON", exact: true });
	await expect.element(toggle()).toHaveAttribute("aria-pressed", "false");
	const original = code().element().textContent;
	await toggle().click();
	await expect.element(toggle()).toHaveAttribute("aria-pressed", "true");
	await expect.element(code()).toMatchTextContent('"id": 9007199254740993');
	await detail().getByRole("button", { name: "Copy parsed JSON", exact: true }).click();
	expect(copy.mock.lastCall![0]).toContain('"id": 9007199254740993');
	expect(JSON.parse(copy.mock.lastCall![0])).toMatchObject({ log_attributes: { request: { path: "/ListOrgs" } } });
	const shared = router.state.location.pathname + router.state.location.search;
	await expect.poll(() => api.preferences.account.logParsedJson).toBe(true);
	await unmount();
	await setup(shared, {}, api.preferences.account);
	await expect.element(toggle()).toHaveAttribute("aria-pressed", "true");
	await toggle().click();
	await expect.poll(() => code().element().textContent).toBe(original);
	await detail().getByRole("button", { name: "Copy JSON", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(original);
});

for (const body of ["plain text log", "malformed JSON log"])
	test(`${body} explains why parsed JSON is unavailable`, async () => {
		await setup();
		await openLog(body);
		await expect.element(detail().getByRole("button", { name: "Parsed JSON", exact: true })).toBeDisabled();
	});

test("plain text log lines keep the Attributes and JSON toggle and its stored view", async () => {
	const { api } = await setup(undefined, {}, { logDetailView: LogDetailView.JSON });
	await lines().getByRole("row").filter({ hasText: "plain text log" }).click();
	const view = detail().getByRole("group", { name: "Detail view" });
	await expect.element(view.getByRole("button", { name: "JSON", exact: true })).toHaveAttribute("aria-pressed", "true");
	await view.getByRole("button", { name: "Attributes", exact: true }).click();
	await expect.element(detail().getByRole("textbox", { name: "Filter attributes" })).toBeVisible();
	await expect.poll(() => api.preferences.account.logDetailView).toBe(LogDetailView.ATTRIBUTES);
});

test("column search suggests loaded log attributes without colliding with fixed columns", async () => {
	await setup(undefined, {
		resource: "cart-handler",
		constructor: "factory",
	});
	await lines().getByRole("row").filter({ hasText: "handled request" }).hover();
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	const search = page.getByRole("combobox", { name: "Search columns", exact: true });
	await search.fill("req");
	await expect.element(page.getByRole("option", { name: "request", exact: true })).toBeVisible();
	const attributes = [
		["time", "time (attribute)", "UTC"],
		["attribute:time", "attribute:time", "distinct"],
		["table-controls", "table-controls", "safe"],
		["resource", "resource (attribute)", "cart-handler"],
		["constructor", "constructor", "factory"],
	] as const;
	for (const [key, label] of attributes) {
		await search.fill(key);
		await page.getByRole("option", { name: label, exact: true }).click();
	}
	await userEvent.keyboard("{Escape}");
	await expect.element(lines().getByRole("columnheader", { name: "Time", exact: true })).toBeVisible();
	await expect.element(lines().getByRole("columnheader", { name: "time (attribute)", exact: true })).toBeVisible();
	const row = lines().getByRole("row").filter({ hasText: "handled request" });
	for (const [, label, value] of attributes) {
		const header = lines().getByRole("columnheader", { name: label, exact: true });
		header.element().scrollIntoView({ block: "nearest", inline: "nearest" });
		await expect.element(header).toBeVisible();
		await expect.element(row.getByRole("cell", { name: value, exact: true })).toBeVisible();
	}
	await expect.element(lines().getByRole("columnheader", { name: "Level", exact: true })).toBeVisible();
});

test("an unmatched key is offered as an attribute column in the same list", async () => {
	await setup();
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("not.loaded");
	await page.getByRole("option", { name: "Add attribute “not.loaded”", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(lines().getByRole("columnheader", { name: "not.loaded", exact: true })).toBeVisible();
});
