import { EventService } from "@gen/loco/event/v1/event_pb";
import { clone, create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { DeploymentSchema, DeploymentService, DeploymentTrigger } from "@gen/loco/deployment/v1/deployment_pb";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ProblemSeverity, ResourceSchema, ResourceService, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { openGroup } from "../fixture";
import { renderResource, resourceFixture } from "./resource-fixture";
import { SAVED } from "../github/github-fixture";
import { WEST } from "../settings/settings-fixture";

const more = () => page.getByRole("button", { name: "More actions", exact: true });

test("incident logs, public URL copy and telemetry links stay scoped to the resource", async () => {
	const fixture = resourceFixture();
	fixture.state.resource.environmentStatuses[0]!.regions[0]!.status = ResourceStatus.DEGRADED;
	fixture.state.resource.environmentStatuses[0]!.regions[0]!.problemSeverity = ProblemSeverity.ERROR;
	fixture.state.resource.environmentStatuses[0]!.regions[0]!.message = "The service exited with code 1.";
	fixture.api.on(ObservabilityService, { queryLogs: () => ({ entries: [] }) });
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	await renderResource(fixture);
	const incident = page.elementLocator(document.querySelector('section[data-slot="incident"]')!);
	await expect.element(incident.getByRole("link", { name: /^Open in Logs/ })).toBeVisible();
	await expect.element(incident.getByLabelText(`Last log lines in ${WEST}`, { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Copy resource URL", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith("https://web.apps.example.test");
	await page.getByRole("button", { name: "Telemetry", exact: true }).click();
	for (const [label, view] of [
		["Logs", "logs"],
		["Metrics", "metrics"],
		["Traces", "traces"],
	] as const) {
		const link = page.getByRole("menuitem", { name: label, exact: true });
		await expect.element(link).toHaveAttribute("href", expect.stringContaining("/observability?"));
		const params = new URL(link.element().getAttribute("href")!, location.origin).searchParams;
		expect(params.getAll("r")).toEqual(["web"]);
		expect(params.get("view") ?? "logs").toBe(view);
	}
});

test("historical metric values use the current limits and range controls update the page URL", async () => {
	const fixture = resourceFixture();
	const deployment = fixture.state.deployments[0]!;
	const spec = deployment.spec!.spec;
	if (spec.case !== "service") throw new Error("Expected service");
	spec.value.regions[WEST] = { ...spec.value.regions[WEST]!, cpu: "500m", memory: "512Mi" };
	const previous = clone(DeploymentSchema, deployment);
	previous.id = "dep-previous";
	previous.createdAt = timestampFromMs(Date.now() - 2 * 3600_000);
	previous.placements[0]!.live = false;
	previous.placements[0]!.startedAt = previous.createdAt;
	if (previous.spec!.spec.case === "service") previous.spec!.spec.value.regions[WEST]!.cpu = "100m";
	fixture.state.deployments.push(previous);
	let historical = false;
	fixture.api.on(ObservabilityService, {
		queryMetrics: (request) => {
			if (request.byPod) return { series: [] };
			let value = 0.25;
			if (request.params!.metricName === "k8s.pod.cpu.usage") value = historical ? 0.05 : 0.45;
			else if (request.params!.metricName.includes("cpu")) value = historical ? 0.5 : 0.9;
			else if (request.params!.metricName === "k8s.pod.memory.working_set") value = 128 * 1024 * 1024;
			return {
				series: [
					{
						resourceId: "res-1",
						points: [{ timestamp: timestampFromMs(Date.now() - (historical ? 20 : 1) * 60_000), value }],
					},
				],
			};
		},
	});
	const { router, queryClient } = await renderResource(fixture);
	await expect.element(page.getByText("0.45 vCPU", { exact: true })).toBeVisible();
	historical = true;
	await queryClient.invalidateQueries();
	await expect.element(page.getByText("0.05 vCPU", { exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("range")).toBeNull();
	await page.getByRole("group", { name: "Time range" }).getByRole("button", { name: "7d", exact: true }).click();
	await expect.element(page.getByText("0.05 vCPU", { exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("range")).toBe("7d");
	for (const [name, limit, labels] of [
		["CPU: average", "limit 0.5 vCPU", ["0", "0.125", "0.25", "0.375", "0.5"]],
		["Memory: average", "limit 512 Mi", ["0", "128", "256", "384", "512"]],
	] as const) {
		const chart = page.getByLabelText(name, { exact: true });
		await expect.element(chart.getByText(limit, { exact: true })).toBeVisible();
		for (const label of labels) await expect.element(chart.getByText(label, { exact: true })).toBeVisible();
	}
	await expect
		.element(
			page.elementLocator(
				document.querySelectorAll('[aria-label="CPU: average"] .recharts-xAxis-tick-labels text')[2]!,
			),
		)
		.toBeVisible();
});

test("the header counts warnings by reading only the last hour of events", async () => {
	const fixture = resourceFixture();
	const warning = (id: string, ageMs: number) => ({
		id,
		resourceId: "res-1",
		environmentId: "env-1",
		type: "resource.degraded",
		severity: "warning",
		occurredAt: timestampFromMs(Date.now() - ageMs),
	});
	const history = [warning("recent", 10 * 60_000), warning("old", 3 * 3_600_000)];
	fixture.api.on(EventService, {
		listEvents: ({ startTime }) => ({
			events: history.filter((event) => startTime === undefined || event.occurredAt.seconds >= startTime.seconds),
		}),
	});
	await renderResource(fixture);
	await expect.element(page.getByLabelText("1 warnings in the last hour", { exact: true })).toBeVisible();
	const { startTime } = fixture.api.requests(EventService, "listEvents")[0]!;
	const hourAgoMs = Date.now() - 3_600_000;
	expect(Number(startTime?.seconds) * 1000).toBeLessThanOrEqual(hourAgoMs + 1000);
	expect(Number(startTime?.seconds) * 1000).toBeGreaterThan(hourAgoMs - 120_000);
});

test("resource activity opens and closes through the URL, image builds are empty and history uses creation time", async () => {
	const fixture = resourceFixture();
	fixture.api.on(EventService, {
		listEvents: () => ({
			events: [
				{
					id: "evt-1",
					resourceId: "res-1",
					resourceName: "Public Shop",
					resourceSlug: "web",
					workspaceId: "ws-1",
					orgId: "org-1",
					environmentId: "env-1",
					type: "resource.degraded",
					severity: "warning",
					region: WEST,
					reason: "restarting",
					message: "The service exited with code 1.",
					occurredAt: timestampFromMs(Date.now()),
					data: { resourceName: "Public Shop" },
				},
			],
		}),
	});
	const { router } = await renderResource(fixture);
	await page.getByRole("button", { name: /^Events/ }).click();
	await expect.element(page.getByRole("dialog", { name: "Public Shop activity", exact: true })).toBeVisible();
	await expect
		.element(
			page
				.getByRole("dialog", { name: "Public Shop activity", exact: true })
				.getByText("The service exited with code 1.", { exact: true }),
		)
		.toBeVisible();
	expect(fixture.api.requests(EventService, "listEvents")).toEqual(
		expect.arrayContaining([expect.objectContaining({ resourceId: "res-1" })]),
	);
	expect(new URLSearchParams(router.state.location.search).get("activity")).toBe("web");
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("dialog", { name: "Public Shop activity", exact: true })).not.toBeInTheDocument();
	expect(new URLSearchParams(router.state.location.search).has("activity")).toBe(false);
	await page.getByRole("tab", { name: /^Builds/ }).click();
	await expect.element(page.getByText("No builds. Public Shop runs a public image.", { exact: true })).toBeVisible();
	await page.getByRole("tab", { name: /^Deployments/ }).click();
	await expect
		.element(
			page
				.getByRole("row")
				.filter({ hasText: fixture.state.deployments[0]!.id.slice(-8) })
				.getByRole("cell")
				.filter({ hasText: "ago" }),
		)
		.toHaveTextContent("30m ago");
});

test("the resource switcher lists the workspace's resources and has no filter when they all fit", async () => {
	const fixture = resourceFixture();
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => ({ resources: [fixture.state.resource] }),
	});
	await renderResource(fixture);
	await page.getByRole("button", { name: "Switch resource", exact: true }).click();
	const current = page.getByRole("option", { name: /^Public Shop/ });
	await expect.element(current.getByText("Ranks products for each shopper", { exact: true })).toBeVisible();
	await expect.element(current.getByText("Current resource", { exact: true })).toBeInTheDocument();
	await expect.element(current).toHaveAttribute("data-checked", "true");
	await expect.element(page.getByPlaceholder("Filter resources", { exact: true })).not.toBeInTheDocument();
});

test("a long resource list shows its first page and the filter finds a resource beyond it on the server", async () => {
	const fixture = resourceFixture();
	const many = Array.from({ length: 30 }, (_, i) =>
		create(ResourceSchema, {
			id: `zzq-${String(i)}`,
			name: `zzq-${String(i).padStart(2, "0")}`,
		}),
	);
	fixture.api.on(ResourceService, {
		listWorkspaceResources: (request) => {
			const matching = many.filter((r) => r.name.includes(request.query));
			return {
				resources: matching.slice(0, request.pageSize),
				nextPageToken: matching.length > request.pageSize ? "more" : "",
			};
		},
	});
	await renderResource(fixture);
	await page.getByRole("button", { name: "Switch resource", exact: true }).click();
	await expect.element(page.getByRole("option", { name: "zzq-00", exact: true })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^Public Shop/ })).toHaveAttribute("data-checked", "true");
	await expect.element(page.getByRole("option", { name: "zzq-29", exact: true })).not.toBeInTheDocument();
	const filter = page.getByPlaceholder("Filter resources", { exact: true });
	await filter.fill("zzq-29");
	await expect.element(page.getByRole("option")).toHaveLength(1);
	await expect.element(page.getByRole("option", { name: "zzq-29", exact: true })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "listWorkspaceResources").at(-1)).toMatchObject({ query: "zzq-29" });
	await filter.fill("zzq-none");
	await expect.element(page.getByText("No resources match.", { exact: true })).toBeVisible();
});

test("the resource switcher keeps its filter when the list fails to load", async () => {
	const fixture = resourceFixture();
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => {
			throw new ConnectError("down", Code.Unavailable);
		},
	});
	await renderResource(fixture);
	await page.getByRole("button", { name: "Switch resource", exact: true }).click();
	await expect.element(page.getByText("Couldn’t load resources", { exact: true })).toBeVisible();
	await expect.element(page.getByPlaceholder("Filter resources", { exact: true })).toBeVisible();
});

test("the resource switcher keeps its error with a busy Retry while a retry is in flight", async () => {
	const fixture = resourceFixture();
	const retried = fixture.api.hold<{ resources: never[] }>();
	let reads = 0;
	fixture.api.on(ResourceService, {
		listWorkspaceResources: async () => {
			reads += 1;
			if (reads === 1) throw new ConnectError("down", Code.Unavailable);
			return await retried.response;
		},
	});
	await renderResource(fixture);
	await page.getByRole("button", { name: "Switch resource", exact: true }).click();
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load resources" });
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(banner.getByRole("button", { name: /Retrying$/ })).toHaveAttribute("aria-busy", "true");
	expect(reads).toBeGreaterThan(1);
	retried.release({ resources: [] });
	await expect.element(banner).not.toBeInTheDocument();
});

test("restart cancellation sends nothing, confirmation sends the source once and failure is shown", async () => {
	const fixture = resourceFixture();
	let fail = false;
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			if (fail) throw new ConnectError("internal error", Code.Internal);
			return {};
		},
	});
	await renderResource(fixture);
	await expect.element(page.getByText("Managed by loco.yaml")).not.toBeInTheDocument();
	const open = async () => {
		await more().click();
		await page.getByRole("menuitem", { name: "Restart", exact: true }).click();
		return page.getByRole("dialog", { name: "Restart Public Shop", exact: true });
	};
	const dialog = await open();
	await expect.element(dialog).toMatchTextContent("Replaces every replica in");
	await expect.element(dialog).toMatchTextContent("Picks up changed secrets.");
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await open();
	await dialog.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(page.getByText("Redeploying Public Shop", { exact: true })).toBeVisible();
	const sent = fixture.api.requests(DeploymentService, "createDeployment");
	expect(sent).toHaveLength(1);
	expect(sent[0]).toMatchObject({
		resourceId: "res-1",
		trigger: DeploymentTrigger.REDEPLOY,
		sourceDeploymentId: fixture.state.deployments[0]!.id,
	});
	expect(sent[0]?.spec).toBeUndefined();
	expect(sent[0]?.commit).toBeUndefined();
	fail = true;
	await open();
	await dialog.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(page.getByText("Redeploying Public Shop failed", { exact: true })).toBeVisible();
});

test("managed spec closes back to its action and variables explain their read-only values and secrets link", async () => {
	const fixture = resourceFixture();
	fixture.state.resource.partial = "recommendation";
	fixture.api.on(ResourceService, {
		getResourceEnv: () => ({ env: { MODE: "production", API_BASE_URL: "https://api.example.test" } }),
	});
	const { router } = await renderResource(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "View spec", exact: true }).click();
	await page.getByRole("dialog").getByRole("button", { name: "Close", exact: true }).click();
	await expect.element(more()).toHaveFocus();
	await page.getByRole("button", { name: "Resource settings", exact: true }).click();
	await openGroup("Environment");
	const variables = page.getByRole("region", { name: /^Variables/ });
	await expect
		.element(variables)
		.toMatchTextContent(
			"Plain values, visible to anyone who can read this resource. For anything sensitive, refer to a secret with ${{ secrets.NAME }}.",
		);
	for (const [name, value] of [
		["MODE", "production"],
		["API_BASE_URL", "https://api.example.test"],
	]) {
		const field = page.getByLabelText(`Value of ${name}`, { exact: true });
		await expect.element(field).toHaveValue(value);
		await expect.element(field).toHaveAttribute("readonly");
	}
	await expect.element(variables.getByRole("button", { name: "Add", exact: true })).not.toBeInTheDocument();
	await variables.getByRole("link", { name: "Manage secrets in production", exact: true }).click();
	expect(router.state.location.pathname).toBe("/org/org-1/wks/ws-1/secrets");
	expect(new URLSearchParams(router.state.location.search).get("env")).toBe("production");
});

test("delete requires the exact name, trims confirmation and locks dismissal until a failed request permits retry", async () => {
	const fixture = resourceFixture();
	fixture.state.resource.partial = "recommendation";
	const held = fixture.api.hold<{}>();
	const retried = fixture.api.hold<{}>();
	fixture.api.on(ResourceService, {
		deleteResource: async () => {
			if (fixture.api.requests(ResourceService, "deleteResource").length === 1) return await held.response;
			return await retried.response;
		},
	});
	const { router } = await renderResource(fixture, "&tab=settings&group=danger");
	const remove = page.getByRole("button", { name: "Delete resource", exact: true });
	await remove.click();
	const dialog = page.getByRole("alertdialog", { name: "Delete Public Shop", exact: true });
	await expect.element(dialog).toMatchTextContent("Type Public Shop to confirm");
	await expect.element(dialog).toMatchTextContent("Deleting here causes drift");
	await expect
		.element(dialog)
		.toMatchTextContent("It is running. Deleting it stops its compute right away and releases its domains");
	const input = dialog.getByRole("textbox");
	const confirm = dialog.getByRole("button", { name: "Delete Public Shop", exact: true });
	await expect.element(input).toHaveFocus();
	await expect.element(confirm).toBeDisabled();
	await input.fill("PUBLIC SHOP");
	await expect.element(confirm).toBeDisabled();
	await input.fill(" Public Shop ");
	await expect.element(confirm).toBeEnabled();
	await userEvent.keyboard("{Escape}");
	await expect.element(remove).toHaveFocus();
	await remove.click();
	await input.fill("Public Shop");
	await confirm.click();
	await expect.element(input).toBeDisabled();
	await expect.element(dialog.getByRole("button", { name: "Cancel", exact: true })).toBeDisabled();
	await userEvent.keyboard("{Escape}");
	await expect.element(dialog).toBeVisible();
	held.fail(new ConnectError("Try again", Code.Unavailable));
	await expect.element(page.getByText("Try again.", { exact: true })).toBeVisible();
	await expect.element(input).toHaveValue("Public Shop");
	await expect.element(confirm).toBeEnabled();
	await confirm.click();
	await expect.poll(() => fixture.api.requests(ResourceService, "deleteResource")).toHaveLength(2);
	expect(fixture.api.requests(ResourceService, "deleteResource")[1]).toMatchObject({ resourceId: "res-1" });
	retried.release({});
	await expect.element(dialog).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { name: "Resources destination", exact: true })).toBeVisible();
	expect(router.state.location.pathname).toBe("/org/org-1/wks/ws-1/resources");
	expect(new URLSearchParams(router.state.location.search).get("env")).toBe("production");
});

function repositoryFixture() {
	const fixture = resourceFixture();
	fixture.api
		.on(GitHubService, { getSource: () => ({ source: SAVED, revision: 3n }) })
		.on(BuildService, { listBuilds: () => ({ builds: [] }) });
	return fixture;
}

test("a service from a repository has Deploy latest beside the history tabs and no source section", async () => {
	await renderResource(repositoryFixture());
	const history = page.getByRole("region", { name: "History", exact: true });
	await expect.element(history.getByRole("button", { name: "Deploy latest", exact: true })).toBeVisible();
	await expect.element(page.getByText("acme/web", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText("Auto-deploy", { exact: true })).not.toBeInTheDocument();
});

test("a service from a repository has its source in settings", async () => {
	await renderResource(repositoryFixture(), "&tab=settings");
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("switch", { name: "Auto-deploy", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Deploy latest", exact: true })).not.toBeInTheDocument();
});

test("a restart confirmed again after a lost reply resends its request, and a new restart picks another key", async () => {
	const fixture = resourceFixture();
	fixture.api
		.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-new" }) })
		.loseReplies(DeploymentService, "createDeployment");
	await renderResource(fixture);
	const dialog = page.getByRole("dialog", { name: "Restart Public Shop", exact: true });
	const confirm = dialog.getByRole("button", { name: "Restart", exact: true });
	const open = async () => {
		await more().click();
		await page.getByRole("menuitem", { name: "Restart", exact: true }).click();
	};
	await open();
	await confirm.click();
	const failed = page.getByText("Redeploying Public Shop failed", { exact: true });
	await expect.element(failed).toBeInTheDocument();
	await expect.element(dialog.getByRole("alert")).toMatchTextContent(/us-ca-1: /);
	await confirm.click();
	await expect.element(dialog).not.toBeInTheDocument();
	await expect.element(failed).not.toBeInTheDocument();
	await open();
	await confirm.click();
	await expect.element(dialog).not.toBeInTheDocument();
	const [lost, retried, next] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(lost?.idempotencyKey).not.toBe("");
	expect(retried).toEqual(lost);
	expect(next?.idempotencyKey).not.toBe(lost?.idempotencyKey);
});

test("a restart runs the version live when it is confirmed, not when its dialog opened", async () => {
	const fixture = resourceFixture();
	const newer = clone(DeploymentSchema, fixture.state.deployments[0]!);
	newer.id = "dep-newer";
	fixture.api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-new" }) });
	const { queryClient } = await renderResource(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Restart", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Restart Public Shop", exact: true });
	await expect.element(dialog).toBeVisible();
	fixture.state.deployments.unshift(newer);
	fixture.state.resource.environmentStatuses[0]!.regions[0]!.deploymentId = newer.id;
	await queryClient.refetchQueries();
	await expect.poll(() => queryClient.isFetching()).toBe(0);
	await dialog.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toMatchObject([
		{ sourceDeploymentId: "dep-newer" },
	]);
});
