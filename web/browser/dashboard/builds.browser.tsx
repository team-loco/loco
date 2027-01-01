import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildSchema, BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { dashboardApi, desktop, setup } from "./dashboard-fixture";

const MINUTE = 60_000;
const SHA = "a1f93c0".padEnd(40, "0");

function build(name: string, status: BuildStatus, extra: MessageInitShape<typeof BuildSchema> = {}) {
	return create(BuildSchema, {
		id: `build-${name}`,
		resourceId: `res-${name}`,
		resourceName: name,
		originEnvironmentId: "env-1",
		status,
		sourceType: "upload",
		createdAt: timestampFromMs(Date.now() - 5 * MINUTE),
		...extra,
	});
}

const listed = [
	build("api", BuildStatus.RUNNING, {
		stage: "Push",
		gitCommit: SHA,
		gitCommitMessage: "Cache session lookups",
		startedAt: timestampFromMs(Date.now() - 65_000),
	}),
	build("worker", BuildStatus.FAILED, {
		stage: "Build",
		startedAt: timestampFromMs(Date.now() - 4 * MINUTE),
		finishedAt: timestampFromMs(Date.now() - 4 * MINUTE + 58_000),
	}),
];

const section = () => page.getByRole("region", { name: "Builds", exact: true });
const row = (resource: string) => section().getByRole("row").filter({ hasText: resource });

test("a waiting build shows its whole reason on hover", async () => {
	const reason = "Waiting for another build to finish: the organization runs 5 builds at once";
	const waiting = build("web", BuildStatus.QUEUED, { message: reason });
	await setup("dashboard", desktop, dashboardApi().on(BuildService, { listBuilds: () => ({ builds: [waiting] }) }));
	await row("web").getByText(reason).hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(reason);
});

test("builds of the environment show their stage, commit and time, and open in their resource", async () => {
	const api = dashboardApi().on(BuildService, {
		listBuilds: () => ({ builds: listed }),
	});
	const { router } = await setup("dashboard", desktop, api);
	await expect.element(row("api")).toMatchTextContent("Building");
	await expect.element(row("api")).toMatchTextContent("Pushing the image");
	await expect.element(row("api")).toMatchTextContent("Cache session lookups");
	await expect.element(row("api")).toMatchTextContent("a1f93c0");
	const elapsed = () => /for 1m \d+s/.exec(row("api").element().textContent)?.[0];
	await expect.poll(elapsed).toBeDefined();
	const first = elapsed();
	await expect.poll(elapsed, { timeout: 3000 }).not.toBe(first);
	await expect.element(row("worker")).toMatchTextContent("Failed");
	await expect.element(row("worker")).toMatchTextContent("in Build");
	await expect.element(row("worker")).toMatchTextContent("No commit");
	await expect.element(row("worker")).toMatchTextContent("took 58s");
	expect(api.requests(BuildService, "listBuilds")[0]).toMatchObject({
		workspaceId: "wks-1",
		originEnvironmentId: "env-1",
		resourceId: "",
		pageSize: 30,
		includeTotalCount: false,
	});
	await row("worker").getByText("worker", { exact: true }).click();
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/wks-1/resource/res-worker");
	const params = new URLSearchParams(router.state.location.search);
	expect([params.get("env"), params.get("hist"), params.get("build")]).toEqual([
		"production",
		"builds",
		"build-worker",
	]);
});

test("an environment without builds says so", async () => {
	await setup("dashboard", desktop);
	await expect.element(section()).toMatchTextContent("No builds in production");
});

test("builds that cannot be loaded offer a retry", async () => {
	let fails = true;
	const api = dashboardApi().on(BuildService, {
		listBuilds: () => {
			if (fails) throw new ConnectError("unavailable", Code.Unavailable);
			return { builds: listed };
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(section()).toMatchTextContent("Couldn’t load builds");
	fails = false;
	await section().getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(row("worker")).toBeVisible();
});

test.each([
	{ width: 1280, size: desktop },
	{ width: 390, size: [390, 844] as [number, number] },
])("at $widthpx every build's time shows without scrolling", async ({ size }) => {
	const named = build("recommendations-ranking-service", BuildStatus.SUCCEEDED, {
		gitCommit: SHA,
		gitCommitMessage: "Raise the index batch size",
		startedAt: timestampFromMs(Date.now() - 27 * MINUTE),
		finishedAt: timestampFromMs(Date.now() - 25 * MINUTE + 41_000),
		createdAt: timestampFromMs(Date.now() - 27 * MINUTE),
	});
	const api = dashboardApi().on(BuildService, {
		listBuilds: () => ({ builds: [...listed, named] }),
	});
	await setup("dashboard", size, api);
	const table = section().getByRole("table", { name: "Builds", exact: true });
	await expect.element(table).toMatchTextContent("a1f93c0");
	const scroller = table.element().parentElement!;
	const header = table.getByRole("columnheader", { name: "When", exact: true }).element();
	await expect
		.poll(() => header.getBoundingClientRect().right, { message: "When is cut off" })
		.toBeLessThanOrEqual(scroller.getBoundingClientRect().right + 1);
});

test("long names and commit messages are truncated at 320px", async () => {
	const long = build("a-resource-with-a-deliberately-long-name-that-cannot-fit", BuildStatus.SUCCEEDED, {
		gitCommit: SHA,
		gitCommitMessage: "Explain in one very long commit subject why the session cache is rebuilt on every deploy",
	});
	const api = dashboardApi().on(BuildService, {
		listBuilds: () => ({ builds: [long] }),
	});
	await setup("dashboard", [320, 700], api);
	const table = section().getByRole("table", { name: "Builds", exact: true });
	await expect.element(table).toMatchTextContent("a1f93c0");
	await expect.poll(() => document.documentElement.scrollWidth).toBeLessThanOrEqual(window.innerWidth);
	const scroller = table.element().parentElement!;
	await expect.poll(() => scroller.scrollWidth).toBeLessThanOrEqual(scroller.clientWidth);
});
