import { TokenService, Scope, EntityType } from "@gen/loco/token/v1/token_pb";
import { Settings } from "@/pages/Settings";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { renderConsole } from "../fixture";
import { base, setup } from "../dashboard/dashboard-fixture";
import { create } from "@bufbuild/protobuf";
import {
	DeploymentService,
	DeploymentPlacementSchema,
	ListDeploymentsResponseSchema,
	type ListDeploymentsResponse,
} from "@gen/loco/deployment/v1/deployment_pb";
import { BuildSchema, BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { ObservabilityService, LogOrder } from "@gen/loco/observability/v1/observability_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { historyFixture, renderHistory, digest } from "./history-fixture";

const section = () => page.getByRole("region", { name: "History", exact: true });
const spec = (index: number) =>
	section().getByRole("button", {
		name: `View spec of ${String(index).padStart(8, "0")}`,
		exact: true,
	});
const dialog = () =>
	page.getByRole("dialog", {
		name: "history-pilot deployment spec",
		exact: true,
	});

test("history starts with bounded requests and exposes columns, accessible actions and restart confirmation", async () => {
	const { api } = await renderHistory();
	await expect.element(section().getByText("1–10 of 121", { exact: false })).toBeVisible();
	const requests = api.requests(DeploymentService, "listDeployments").filter((r) => r.startTime === undefined);
	expect(requests.length).toBeGreaterThan(0);
	expect(requests.every((r) => [1, 10].includes(r.pageSize) && r.pageToken === "")).toBe(true);
	for (const name of ["Deployed by", "Started", "Duration", "Spec", "Deployment ID"])
		await expect.element(section().getByRole("columnheader", { name, exact: true })).toBeVisible();
	await expect.element(section().getByRole("columnheader", { name: "Message", exact: true })).not.toBeInTheDocument();
	await expect.element(section().getByText("CLI", { exact: true }).first()).toBeVisible();
	await section().getByRole("button", { name: "Add a column", exact: true }).click();
	await page.getByRole("option", { name: "Message", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect
		.element(
			section().getByRole("cell", {
				name: "Add the release checklist",
				exact: true,
			}),
		)
		.toBeVisible();
	await section().getByRole("button", { name: "Actions for 00000001", exact: true }).click();
	await expect.element(page.getByRole("menu")).toHaveFocus();
	await expect.element(page.getByRole("menuitem", { name: "View spec", exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await page.getByRole("menuitem", { name: "Restart", exact: true }).click();
	const restart = page.getByRole("dialog", {
		name: "Restart history-pilot",
		exact: true,
	});
	await expect.element(restart.getByText("Picks up changed secrets.", { exact: false })).toBeVisible();
	await restart.getByRole("button", { name: "Cancel", exact: true }).click();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await expect
		.element(page.getByRole("menuitem", { name: "Delete resource", exact: true }))
		.not.toHaveAttribute("aria-disabled", "true");
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(() => api.requests(DeploymentService, "queryDeploymentBuckets").some((r) => r.resourceIds[0] === "res-0"))
		.toBe(true);
});

test("spec selection, downloads, wrapping and comparison remain usable on desktop and phone", async () => {
	await renderHistory();
	await spec(1).click();
	const d = dialog();
	const body = () => d.element().querySelector('[data-slot="spec-body"]')!;
	const overflow = () => body().scrollWidth - body().clientWidth;
	const wrap = d.getByRole("button", { name: "Wrap lines", exact: true });
	await expect.element(wrap).toHaveAttribute("aria-pressed", "true");
	await expect.poll(overflow).toBe(0);
	await expect.element(d.getByRole("button", { name: "Copy spec", exact: true })).toBeVisible();
	await wrap.click();
	await expect.element(wrap).toHaveAttribute("aria-pressed", "false");
	await expect.poll(overflow).toBeGreaterThan(0);
	await wrap.click();
	await d.getByRole("button", { name: "Close", exact: true }).click();
	await expect.element(d).not.toBeInTheDocument();
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	await spec(0).click();
	await expect.element(d).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(d).not.toBeInTheDocument();
	await page.viewport(1280, 900);
	await spec(0).click();
	const downloads: string[] = [];
	const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
		downloads.push(this.download);
	});
	onTestFinished(() => {
		click.mockRestore();
	});
	const picker = d.getByRole("button", { name: "Deployment", exact: true });
	const download = d.getByRole("button", { name: "Download spec", exact: true });
	await expect.element(picker).toMatchTextContent(/^00000000 \([^)]+\)$/);
	await expect.element(download).toHaveAttribute("title", "Download deployment-00000000.yaml");
	await download.click();
	await picker.click();
	await page.getByRole("menuitemradio", { name: /00000001/ }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(picker).toMatchTextContent(/^00000001 \([^)]+\)$/);
	await expect.element(download).toHaveAttribute("title", "Download deployment-00000001.yaml");
	await download.click();
	expect(downloads).toEqual(["deployment-00000000.yaml", "deployment-00000001.yaml"]);
	await d.getByRole("button", { name: "Compare with…", exact: true }).click();
	await expect
		.element(d.getByRole("button", { name: "Compare with", exact: true }))
		.toMatchTextContent(/^[a-z0-9]{8} \([^)]+\)$/);
	const edges = () =>
		[...body().querySelectorAll("span")]
			.filter((s) => s.textContent.includes("sha256"))
			.map((s) => s.getBoundingClientRect().right - body().getBoundingClientRect().right);
	await expect.poll(edges).toHaveLength(2);
	await expect.poll(overflow).toBe(0);
	await expect
		.poll(() => {
			const values = edges();
			return values.length === 2 && values.every((e) => e <= 1);
		})
		.toBe(true);
	await wrap.click();
	await expect.poll(overflow).toBeGreaterThan(0);
	await expect
		.poll(() => {
			const values = edges();
			return values.length === 2 && values.every((e) => e > 1);
		})
		.toBe(true);
	await wrap.click();
	await expect.poll(() => body().querySelectorAll('[data-slot="skipped-rows"]').length).toBe(0);
	await d.getByRole("button", { name: "Diff only", exact: true }).click();
	await expect.poll(() => body().querySelectorAll('[data-slot="skipped-rows"]').length).toBeGreaterThan(0);
	await d.getByRole("button", { name: "Stop comparing", exact: true }).click();
	await d.getByRole("button", { name: "Deployment", exact: true }).click();
	await expect
		.element(page.getByRole("menuitemradio", { name: /00000003/ }))
		.toMatchTextContent(/^[a-z0-9]{8} \([^)]+\)$/);
	await expect.element(page.getByRole("menuitemradio", { name: /00000000/ })).toMatchTextContent(/running$/);
	await userEvent.keyboard("{Escape}{Escape}");
	await expect.element(d).not.toBeInTheDocument();
});

test("failed pages retry with the same token and pending pages retain their rows and label", async () => {
	const fixture = historyFixture();
	const { api, state } = fixture;
	await renderHistory(fixture);
	await section().getByRole("button", { name: "50", exact: true }).click();
	await expect.element(section().getByText("1–50 of 121", { exact: false })).toBeVisible();
	state.failNext = true;
	const next = section().getByRole("button", {
		name: "Next page",
		exact: true,
	});
	await next.click();
	await expect.element(section().getByText("Couldn’t load deployments", { exact: true })).toBeVisible();
	await section().getByRole("button", { name: "Previous page", exact: true }).click();
	await expect.element(section().getByText("1–50 of 121", { exact: false })).toBeVisible();
	next.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(section().getByText("51–100 of 121", { exact: false })).toBeVisible();
	await expect.element(spec(50)).toBeVisible();
	await expect.element(section().getByText("Couldn’t load deployments", { exact: true })).not.toBeInTheDocument();
	const held = api.hold<ListDeploymentsResponse>();
	state.held = held;
	await next.click();
	await expect
		.poll(() => api.requests(DeploymentService, "listDeployments").some((r) => r.pageToken === "100"))
		.toBe(true);
	await expect.element(section().getByText("Page 2", { exact: true })).toBeVisible();
	await expect.element(section().getByText("51–100 of 121", { exact: false })).toBeVisible();
	await expect.element(spec(50)).toBeVisible();
	state.held = undefined;
	held.release(
		create(ListDeploymentsResponseSchema, {
			deployments: fixture.deployments.slice(100),
			totalCount: 121,
			nextPageToken: "",
		}),
	);
	await expect.element(section().getByText("101–121 of 121", { exact: false })).toBeVisible();
	await expect.element(section().getByText("Page 3", { exact: true })).toBeVisible();
	await expect.element(next).toBeDisabled();
	const older = api.requests(DeploymentService, "listDeployments").filter((r) => r.pageToken !== "");
	expect(older[0]).toEqual(older[1]);
	expect(older.every((r) => r.pageSize === 50)).toBe(true);
});

test("build links filter deployments and historical failures keep bounded logs and noncancelable actions", async () => {
	const { api, builds, router } = await renderHistory();
	const deployed = builds[2]!,
		failed = builds[3]!;
	await section()
		.getByRole("button", {
			name: `Build ${deployed.id.slice(-8)}`,
			exact: true,
		})
		.click();
	await expect
		.element(section().getByRole("tab", { name: "Builds", exact: true }))
		.toHaveAttribute("aria-selected", "true");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("hist")).toBe("builds");
	await expect.element(section().getByText("Olivia Owner", { exact: true }).first()).toBeVisible();
	await expect.element(section().getByText(digest.slice(0, 19), { exact: true }).first()).toBeVisible();
	await expect
		.poll(() =>
			api.requests(DeploymentService, "listDeployments").some((r) => r.buildId === deployed.id && r.pageSize === 1),
		)
		.toBe(true);
	await section().getByRole("button", { name: "Deployments using this build", exact: true }).click();
	await expect
		.element(
			section().getByRole("button", {
				name: "Clear build filter",
				exact: true,
			}),
		)
		.toBeVisible();
	await expect.element(spec(1)).toBeVisible();
	await section().getByRole("button", { name: "Clear build filter", exact: true }).click();
	await section().getByRole("tab", { name: "Builds", exact: true }).click();
	await expect.element(section().getByRole("columnheader", { name: "Time", exact: true })).toBeVisible();
	const fact = (label: string) =>
		[...document.querySelectorAll("dt")].find((term) => term.textContent === label)?.nextElementSibling?.textContent;
	await expect.poll(() => fact("Started from")).toBe("CLI");
	expect(fact("Builder")).toBe("Dockerfile");
	expect(fact("Dockerfile path")).toBe("ci/Dockerfile");
	await section()
		.getByRole("button", {
			name: `Actions for build ${deployed.id.slice(-8)}`,
			exact: true,
		})
		.click();
	await page
		.getByRole("menuitem", {
			name: "Deployments using this build",
			exact: true,
		})
		.click();
	await expect
		.element(
			section().getByRole("button", {
				name: "Clear build filter",
				exact: true,
			}),
		)
		.toBeVisible();
	await section().getByRole("button", { name: "Clear build filter", exact: true }).click();
	await section().getByRole("tab", { name: "Builds", exact: true }).click();
	await section()
		.getByRole("button", {
			name: `Hide build ${deployed.id.slice(-8)}`,
			exact: true,
		})
		.click();
	await section()
		.getByRole("button", {
			name: `Show build ${failed.id.slice(-8)}`,
			exact: true,
		})
		.click();
	await expect.element(section().getByText(failed.message, { exact: true })).toBeVisible();
	await expect.element(section().getByText("Pilot build step failed", { exact: true })).toBeVisible();
	const link = section().getByRole("link", {
		name: /^Open in Logs/,
	});
	const query = new URL(link.element().getAttribute("href")!, location.origin).searchParams;
	expect(query.get("q")).toBe(`build:${failed.id}`);
	expect(query.has("range")).toBe(false);
	expect(query.has("from")).toBe(true);
	expect(query.has("to")).toBe(true);
	expect(Number(query.get("from"))).toBeLessThan(Number(query.get("to")));
	expect(Number(query.get("to"))).toBeLessThan(Date.now() - 86400000);
	const logs = api.requests(ObservabilityService, "queryLogs").find((r) => r.params!.query === `build:${failed.id}`);
	expect(logs).toMatchObject({
		scope: { environmentId: "" },
		params: { order: LogOrder.NEWEST_FIRST },
	});
	await expect.element(section().getByRole("button", { name: "Cancel build", exact: true })).not.toBeInTheDocument();
	await section()
		.getByRole("button", {
			name: `Actions for build ${failed.id.slice(-8)}`,
			exact: true,
		})
		.click();
	await expect
		.element(page.getByRole("menuitem", { name: "Build logs", exact: true }))
		.toHaveAttribute("href", expect.stringContaining(`q=build:${failed.id}`));
	await expect.element(page.getByRole("menuitem", { name: "Cancel build", exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	expect(api.requests(BuildService, "cancelBuild")).toHaveLength(0);
});

test("expanding a running build tails its logs", async () => {
	const { api, builds } = await renderHistory();
	const running = builds[1]!;
	await section().getByRole("tab", { name: "Builds", exact: true }).click();
	await section()
		.getByRole("button", { name: `Show build ${running.id.slice(-8)}`, exact: true })
		.click();
	await expect
		.poll(() => api.requests(ObservabilityService, "tailLogs").find((r) => r.params?.query === `build:${running.id}`))
		.toMatchObject({ params: { startTime: running.createdAt } });
});

test("public networking reports the absence of an application domain", async () => {
	const fixture = historyFixture();
	await setup("resource", [1280, 900], fixture.api, "?env=production&tab=settings&group=network");
	const networking = page.getByRole("region", {
		name: "Access and domains",
		exact: true,
	});
	await networking.getByRole("switch", { name: "Public", exact: true }).click();
	await expect.element(networking.getByText("no app domain", { exact: true })).toBeVisible();
});

test("a workspace name edit can be discarded without sending an update", async () => {
	const fixture = historyFixture();
	fixture.api
		.on(OrgService, { getOrg: () => ({ organization: { id: "org-1", name: "acme" } }) })
		.on(WorkspaceService, { listWorkspaceMembers: () => ({}) });
	await renderConsole(<Settings />, {
		api: fixture.api,
		route: `${base}/settings?scope=workspace`,
		path: "/org/:orgId/wks/:workspaceId/settings",
	});
	const name = page.getByPlaceholder("storefront", { exact: true });
	await expect.element(name).toBeEnabled();
	await name.fill("shared-edited");
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Discard", exact: true }).click();
	await expect.element(name).toHaveValue("shared");
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).not.toBeInTheDocument();
	expect(fixture.api.requests(WorkspaceService, "updateWorkspace")).toHaveLength(0);
});

test("a resource reader can compare a past spec but cannot restart, roll back or delete", async () => {
	const fixture = historyFixture();
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ scope: Scope.READ, entityType: EntityType.RESOURCE, entityId: "res-0" }] }),
	});
	await renderHistory(fixture);
	await expect
		.element(section().getByRole("button", { name: "Actions for 00000000", exact: true }))
		.not.toBeInTheDocument();
	await section().getByRole("button", { name: "Actions for 00000001", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Compare spec with current", exact: true })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: "View spec", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("menuitem", { name: "Roll back to this", exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	const restart = page.getByRole("menuitem", { name: "Restart", exact: true });
	await expect.element(restart).toBeDisabled();
	await expect.element(restart).toHaveAttribute("title", "Needs write access to this resource");
	await expect.element(page.getByRole("menuitem", { name: /^Roll back/ })).toBeDisabled();
});

test("a writer can restart but resource deletion needs admin access", async () => {
	const fixture = historyFixture();
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ scope: Scope.WRITE, entityType: EntityType.ORGANIZATION, entityId: "org-1" }] }),
	});
	const { router } = await renderHistory(fixture);
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await expect
		.element(page.getByRole("menuitem", { name: "Restart", exact: true }))
		.not.toHaveAttribute("aria-disabled", "true");
	await expect.element(page.getByRole("menuitem", { name: "Delete resource", exact: true })).toBeDisabled();
	await userEvent.keyboard("{Escape}");
	await router.navigate({ search: "?env=production&tab=settings&group=danger" });
	await expect.element(page.getByRole("button", { name: "Delete resource", exact: true })).toBeDisabled();
});

test("a link to a build opens that build over the build history, and closing it leaves the history", async () => {
	const fixture = historyFixture();
	const failed = fixture.builds[3]!;
	const { router } = await setup(
		"resource",
		[1280, 900],
		fixture.api,
		`?env=production&hist=builds&build=${failed.id}`,
	);
	const opened = page.getByRole("dialog", { name: `Build ${failed.id.slice(-8)}`, exact: true });
	await expect.element(opened.getByText(failed.message, { exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(opened).not.toBeInTheDocument();
	expect(new URLSearchParams(router.state.location.search).has("build")).toBe(false);
	await expect
		.element(section().getByRole("tab", { name: "Builds", exact: true }))
		.toHaveAttribute("aria-selected", "true");
});

test("a linked build shows its facts and log, copies its ID and opens its deployments", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const fixture = historyFixture();
	const deployed = fixture.builds[2]!;
	await setup("resource", [1280, 900], fixture.api, `?env=production&hist=builds&build=${deployed.id}`);
	const opened = page.getByRole("dialog", { name: `Build ${deployed.id.slice(-8)}`, exact: true });
	await expect.element(opened.getByText("Succeeded", { exact: true })).toBeVisible();
	await expect.element(opened.getByText("1m 48s", { exact: true })).toBeVisible();
	await expect.element(opened.getByText("ci/Dockerfile", { exact: true })).toBeVisible();
	await expect
		.element(opened.getByRole("link", { name: /^Open in Logs/ }))
		.toHaveAttribute("href", expect.stringContaining(`q=build:${deployed.id}`));
	await opened.getByRole("button", { name: `Copy build ID ${deployed.id.slice(-8)}`, exact: true }).click();
	expect(copy).toHaveBeenCalledWith(deployed.id);
	await opened.getByRole("button", { name: "Deployments using this build", exact: true }).click();
	await expect.element(opened).not.toBeInTheDocument();
	await expect.element(section().getByRole("button", { name: "Clear build filter", exact: true })).toBeVisible();
	await expect.element(spec(1)).toBeVisible();
});

test("the dialog of a running build follows it to its failure", async () => {
	const fixture = historyFixture();
	const failed = fixture.builds[3]!;
	let current = create(BuildSchema, { ...failed, status: BuildStatus.RUNNING, message: "", finishedAt: undefined });
	fixture.api.on(BuildService, { getBuild: () => ({ build: current }) });
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	await setup("resource", [1280, 900], fixture.api, `?env=production&hist=builds&build=${failed.id}`);
	const opened = page.getByRole("dialog", { name: `Build ${failed.id.slice(-8)}`, exact: true });
	await expect.element(opened.getByText("Building", { exact: true })).toBeVisible();
	current = failed;
	await vi.advanceTimersByTimeAsync(15_000);
	await expect.element(opened.getByText(failed.message, { exact: true })).toBeVisible();
	await expect.element(opened.getByText("Failed", { exact: true })).toBeVisible();
});

test("the dialog of a repository build names its builder once the source is downloaded", async () => {
	const fixture = historyFixture();
	const waiting = create(BuildSchema, { ...fixture.builds[0]!, sourceType: "github", gitRepository: "acme/web" });
	let current = waiting;
	fixture.api.on(BuildService, { getBuild: () => ({ build: current }) });
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	await setup("resource", [1280, 900], fixture.api, `?env=production&hist=builds&build=${waiting.id}`);
	const opened = page.getByRole("dialog", { name: `Build ${waiting.id.slice(-8)}`, exact: true });
	await expect.element(opened).toHaveFocus();
	await expect.element(opened.getByText("Source", { exact: true })).toBeVisible();
	await expect.element(opened.getByText("Created", { exact: true })).toBeVisible();
	await expect.element(opened.getByText("Builder", { exact: true })).not.toBeInTheDocument();
	current = create(BuildSchema, { ...waiting, status: BuildStatus.RUNNING, sourceSize: 10n });
	await vi.advanceTimersByTimeAsync(15_000);
	await expect.element(opened.getByText("Builder", { exact: true })).toBeVisible();
	await expect.element(opened.getByText("Railpack", { exact: true })).toBeVisible();
});

test("an image shows short and its copy button copies the full reference", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	await renderHistory();
	await expect.element(section().getByText("1–10 of 121", { exact: false })).toBeVisible();
	await section().getByRole("button", { name: "Copy image", exact: true }).first().click();
	await expect.poll(() => copy.mock.calls.length).toBe(1);
	expect(copy.mock.calls[0]?.[0]).toMatch(/^example\.invalid\/browser-pilot:release-\d{3}@sha256:\d+a+$/);
	await expect.element(section().getByText("example.invalid/browser-pilot", { exact: false })).not.toBeInTheDocument();
});

test("rolling back one region leaves the deployment's other regions alone", async () => {
	const fixture = historyFixture();
	for (const deployment of fixture.deployments.slice(0, 3))
		deployment.placements.push(
			create(DeploymentPlacementSchema, {
				region: "us-va-1",
				live: deployment.placements[0]!.live,
			}),
		);
	fixture.api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "deploy-new" }) });
	await renderHistory(fixture);
	await section().getByRole("button", { name: "Actions for 00000001", exact: true }).click();
	await page.getByRole("menuitem", { name: "Roll back to this in us-va-1", exact: true }).click();
	const question = page.getByRole("dialog", { name: "Roll back history-pilot", exact: true });
	await expect.element(question).toMatchTextContent("Creates a new deployment in us-va-1 from the spec");
	await question.getByRole("button", { name: "Roll back to", exact: true }).click();
	await page.getByRole("menuitemradio", { name: /release-003/ }).click();
	await question.getByRole("button", { name: "Roll back", exact: true }).click();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(fixture.api.requests(DeploymentService, "createDeployment")[0]).toMatchObject({
		regions: ["us-va-1"],
		sourceDeploymentId: fixture.deployments[2]!.id,
	});
});

test("a rollback confirmed again after a lost reply resends its request, and another target picks another key", async () => {
	const fixture = historyFixture();
	fixture.api
		.on(DeploymentService, { createDeployment: () => ({ deploymentId: "deploy-new" }) })
		.loseReplies(DeploymentService, "createDeployment", 2);
	await renderHistory(fixture);
	await section().getByRole("button", { name: "Actions for 00000001", exact: true }).click();
	await page.getByRole("menuitem", { name: /^Roll back to this/ }).click();
	const question = page.getByRole("dialog", { name: "Roll back history-pilot", exact: true });
	const confirm = question.getByRole("button", { name: "Roll back", exact: true });
	const sent = () => fixture.api.requests(DeploymentService, "createDeployment");
	await confirm.click();
	await expect.poll(sent).toHaveLength(1);
	await expect.element(question.getByRole("alert")).toBeVisible();
	await confirm.click();
	await expect.poll(sent).toHaveLength(2);
	await question.getByRole("button", { name: "Roll back to", exact: true }).click();
	await page.getByRole("menuitemradio", { name: /release-003/ }).click();
	await confirm.click();
	await expect.element(question).not.toBeInTheDocument();
	const [lost, retried, other] = sent();
	expect(lost?.idempotencyKey).not.toBe("");
	expect(retried).toEqual(lost);
	expect(other?.sourceDeploymentId).toBe(fixture.deployments[2]!.id);
	expect(other?.idempotencyKey).not.toBe(lost?.idempotencyKey);
});
