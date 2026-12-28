import { clone, create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	ActivitySchema,
	DeploymentSchema,
	DeploymentPlacementSchema,
	WatchDeploymentResponseSchema,
	type WatchDeploymentResponse,
	DeploymentService,
	DeploymentStatus,
	DeploymentTrigger,
	PlacementStatus,
	ProblemSchema,
	SourceCommitSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { PrincipalSnapshotSchema } from "@gen/loco/audit/v1/audit_pb";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { LogLevel, LogOrder, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ProblemSeverity, RegionStatusSchema, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import type { QueryClient } from "@tanstack/react-query";
import { type Locator, page, userEvent } from "vitest/browser";
import { progressFixture, renderProgress, at, REGION } from "./progress-fixture";
import { BUILD_LOG_LIMIT } from "@/pages/resource/useBuilds";

const panel = (name: string) => page.getByRole("region", { name, exact: true });

test("building shows its saved spec and copyable ID before replicas can expand", async () => {
	const f = progressFixture(DeploymentStatus.BUILDING);
	f.current.placements[0]!.status = PlacementStatus.PENDING;
	await renderProgress(f);
	const p = panel("Building");
	await expect.element(p.getByRole("group", { name: "Rollout", exact: true })).toMatchTextContent("Triggered by");
	await expect.element(p.getByRole("button", { name: /^Deploy\s*,/ })).toBeDisabled();
	const events = new URL(
		p.getByRole("link", { name: "Events", exact: true }).element().getAttribute("href")!,
		location.origin,
	);
	expect(events.pathname).toMatch(/\/observability$/);
	expect(events.searchParams.get("q")).toBe(`deployment:${f.current.id}`);
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	await p.getByTitle("Copy deployment ID").click();
	expect(copy).toHaveBeenCalledWith(f.current.id);
	await p.getByRole("button", { name: "Spec", exact: true }).click();
	await expect.element(p.getByText("0.1 vCPU, 128 Mi", { exact: true })).toBeVisible();
	await expect.element(p.getByText("/health every 10s", { exact: true })).toBeVisible();
});

test("a deployment a push started names the pusher and the commit", async () => {
	const f = progressFixture(DeploymentStatus.BUILDING);
	f.current.trigger = DeploymentTrigger.PUSH;
	f.current.requestedBy = create(PrincipalSnapshotSchema, { type: "system", name: "octocat", credentialType: "none" });
	f.current.commit = create(SourceCommitSchema, { sha: "0123456789abcdef0123456789abcdef01234567" });
	await renderProgress(f);
	await expect
		.element(panel("Building").getByRole("group", { name: "Rollout", exact: true }))
		.toMatchTextContent("Pushed by octocat (0123456)");
});

test("deploy replicas expose starting, serving and draining state with a live countdown", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	await renderProgress();
	const p = panel("Deploying");
	await expect.element(p.getByRole("button", { name: /^Deploy\s*,/ })).toHaveAttribute("aria-expanded", "true");
	const current = p.getByRole("region", { name: "New version", exact: true });
	const previous = p.getByRole("region", { name: "Previous version", exact: true });
	for (const text of ["progress-new-1", "worker-east-3", "Starting", "Waiting for readiness"])
		await expect.element(current.getByText(text, { exact: true })).toBeVisible();
	await expect.element(previous.getByRole("listitem")).toHaveLength(2);
	for (const text of ["Serving", "Stopping"])
		await expect.element(previous.getByText(text, { exact: true })).toBeVisible();
	await expect.element(previous.getByRole("progressbar")).not.toBeInTheDocument();
	await expect.element(previous.getByText("50s left", { exact: true })).toBeVisible();
	await vi.advanceTimersByTimeAsync(2000);
	await expect.element(previous.getByText("48s left", { exact: true })).toBeVisible();
});

test("failed rollout diagnostics keep surviving replicas, compare and historical replica/build log links", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	await renderProgress(f);
	const p = panel("Deploy failed");
	await expect.element(p.getByRole("button", { name: "Compare spec", exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Deployment failed", exact: true })).not.toBeInTheDocument();
	await expect.element(p.getByText("v1 is still serving on 1 replica.", { exact: false })).toBeVisible();
	await expect
		.element(p.getByRole("alert").getByText("A replica keeps restarting. Check its logs.", { exact: false }))
		.toBeVisible();
	const links = p.getByRole("link", { name: /^Open in Logs/ });
	const failing = p.getByRole("region", { name: "New version", exact: true }).getByText("Failing", { exact: true });
	await expect.element(failing).toBeVisible();
	await expect.element(links).toHaveLength(1);
	await p.getByRole("button", { name: /^Build\s*,/ }).click();
	await expect.element(failing).not.toBeInTheDocument();
	await expect.element(links).toHaveLength(2);
	let query = new URL(links.first().element().getAttribute("href")!, location.origin).searchParams;
	expect(query.get("r")).toBe("progress-ui");
	expect(query.get("q")).toBe("replica:progress-new-1");
	await expect.element(links.last()).toHaveAttribute("href", expect.stringContaining("q=build"));
	await p.getByRole("button", { name: /^Build\s*,/ }).click();
	await expect.element(links).toHaveLength(1);
	await p.getByRole("button", { name: /^Deploy\s*,/ }).click();
	await expect.element(failing).toBeVisible();
	await page.getByRole("button", { name: "1, Failing", exact: true }).click();
	const replica = page.getByRole("link", { name: "Replica logs", exact: true });
	query = new URL(replica.element().getAttribute("href")!, location.origin).searchParams;
	expect(query.get("q")).toBe("replica:progress-new-1");
	expect(Math.abs(Number(query.get("at")) - at)).toBeLessThan(1);
	await userEvent.keyboard("{Escape}");
});

test("an old failure keeps its failed card with its bounded logs", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true, removed: true });
	await renderProgress(f);
	const p = panel("Deploy failed");
	await expect.element(p).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Deployment failed", exact: true })).not.toBeInTheDocument();
	await expect.element(p.getByText("v1 is still serving on 1 replica.", { exact: false })).toBeVisible();
	await expect.element(p.getByText("Process exited with code 1", { exact: true })).toBeVisible();
	await expect
		.element(p.getByRole("table", { name: "Last log lines", exact: true }))
		.toMatchTextContent("After failure");
	const requests = f.api.requests(ObservabilityService, "queryLogs");
	expect(requests).toHaveLength(1);
	expect(requests[0]).toMatchObject({
		scope: { environmentId: "env-1", resourceIds: ["res-0"] },
		params: { query: "replica:progress-new-1" },
	});
	expect(Number(requests[0]!.params!.startTime!.seconds) * 1000).toBe(Math.floor((at - 300000) / 1000) * 1000);
	expect(Number(requests[0]!.params!.endTime!.seconds) * 1000).toBe(Math.floor((at + 300000) / 1000) * 1000);
});

/** The deployment finished running; the region's problem is no rollout's. */
function degradedRunning(f: ReturnType<typeof progressFixture>) {
	f.current.status = DeploymentStatus.RUNNING;
}

test("a degraded running deployment's problem card rolls back to the last healthy deployment", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	degradedRunning(f);
	await renderProgress(f);
	await expect.element(page.getByRole("heading", { name: "Service degraded", exact: true })).toBeVisible();
	const incident = page.elementLocator(document.querySelector('section[data-slot="incident"]')!);
	const link = incident.getByRole("link", { name: /^Open in Logs/ });
	const query = new URL(link.element().getAttribute("href")!, location.origin).searchParams;
	expect(query.get("q")).toBe("replica:progress-new-1");
	expect(Number(query.get("at"))).toBe(at);
	expect(Number(query.get("from"))).toBe(at - 300000);
	expect(Number(query.get("to"))).toBe(at + 300000);
	await expectRollbackSent(f);
});

test("a failed card rolls back to the last healthy deployment", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	await renderProgress(f);
	await expect.element(panel("Deploy failed")).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Service degraded", exact: true })).not.toBeInTheDocument();
	await expectRollbackSent(f);
});

async function expectRollbackSent(f: ReturnType<typeof progressFixture>) {
	await page.getByRole("button", { name: "Roll back", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Roll back progress-ui", exact: true });
	await dialog.getByRole("button", { name: "Roll back", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	const sent = f.api.requests(DeploymentService, "createDeployment");
	expect(sent).toHaveLength(1);
	expect(sent[0]).toMatchObject({
		environmentId: "env-1",
		regions: [REGION],
		trigger: DeploymentTrigger.ROLLBACK,
		sourceDeploymentId: f.previous.id,
	});
	expect(sent[0]!.spec).toBeUndefined();
	expect(sent[0]!.commit).toBeUndefined();
}

test("reported exit/restart details remain visible and a reader cannot roll back", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, {
		historical: true,
		details: "Back-off restarting failed container",
		facts: { exitCode: 1, restarts: 3 },
	});
	degradedRunning(f);
	f.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ scope: Scope.READ, entityType: EntityType.ORGANIZATION, entityId: "org-1" }] }),
	});
	await renderProgress(f);
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	for (const text of [/^Exit code\s*1$/, /^Restarts\s*3$/, "Back-off restarting failed container"])
		await expect.element(page.getByText(text).first()).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Roll back", exact: true })).toBeDisabled();
	expect(f.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("cancel confirmation can be declined and confirmation sends only the selected deployment", async () => {
	const f = progressFixture();
	await renderProgress(f);
	const cancel = panel("Deploying").getByRole("button", { name: "Cancel", exact: true });
	await cancel.click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toMatchTextContent("go back to the version that served them before");
	await dialog.getByRole("button", { name: "Keep deployment", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(f.api.requests(DeploymentService, "cancelDeployment")).toHaveLength(0);
	await cancel.click();
	await dialog.getByRole("button", { name: "Cancel deployment", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(f.api.requests(DeploymentService, "cancelDeployment")).toMatchObject([
		{ deploymentId: f.current.id, rollbackFinishedRegions: false },
	]);
});

test("a finished placement cannot be canceled", async () => {
	const f = progressFixture(DeploymentStatus.DEPLOYING, { started: true });
	await renderProgress(f);
	const p = panel("Deploying");
	await expect.element(p).toBeVisible();
	await expect
		.element(p.getByRole("region", { name: "New version", exact: true }).getByText("Starting", { exact: true }))
		.toBeVisible();
	await expect.element(p.getByRole("button", { name: "Cancel", exact: true })).not.toBeInTheDocument();
});

test("running without a start time offers Cancel, while a started rollout offers Dismiss", async () => {
	const f = progressFixture(DeploymentStatus.RUNNING);
	f.current.placements[0]!.status = PlacementStatus.RUNNING;
	const first = await renderProgress(f);
	await expect.element(panel("Deployed")).toBeVisible();
	await expect.element(panel("Deployed").getByRole("button", { name: "Cancel", exact: true })).toBeVisible();
	await expect.element(panel("Deployed").getByRole("button", { name: "Dismiss", exact: true })).not.toBeInTheDocument();
	await first.unmount();
	first.queryClient.clear();
	const started = progressFixture(DeploymentStatus.RUNNING, { started: true });
	started.current.placements[0]!.status = PlacementStatus.RUNNING;
	await renderProgress(started);
	await expect.element(panel("Deployed")).toBeVisible();
	await expect.element(panel("Deployed").getByRole("button", { name: "Cancel", exact: true })).not.toBeInTheDocument();
	await panel("Deployed").getByRole("button", { name: "Dismiss", exact: true }).click();
	await expect.element(panel("Deployed")).not.toBeInTheDocument();
});

test("a restart groups current-revision replicas separately and counts readiness from that revision", async () => {
	const f = progressFixture();
	const placement = f.current.placements[0]!;
	placement.currentRevision = 3n;
	const serving = placement.replicas[0]!;
	serving.state = "Serving";
	serving.ready = true;
	placement.replicas = [
		{
			...serving,
			name: "progress-restart-1",
			uid: "restart-1",
			placementRevision: 3n,
			ready: false,
			state: "Starting",
		},
		serving,
		{ ...serving, name: "progress-new-2", uid: "replica-2" },
		placement.replicas[1]!,
	];
	f.activity.push(
		create(ActivitySchema, {
			seq: 1n,
			revision: 2n,
			at: timestampFromMs(Date.now() - 45000),
			region: REGION,
			message: "Deployment requested",
		}),
		create(ActivitySchema, {
			seq: 2n,
			revision: 3n,
			at: timestampFromMs(Date.now() - 3000),
			severity: "info",
			replicaName: "progress-restart-1",
			message: "Starting",
			region: REGION,
		}),
	);
	f.resource.environmentStatuses[0]!.regions[0]!.replicas = placement.replicas;
	await renderProgress(f);
	const p = panel("Deploying");
	await expect
		.element(p.getByRole("region", { name: "New version", exact: true }).getByRole("listitem"))
		.toHaveLength(1);
	await expect
		.element(p.getByRole("region", { name: "New version", exact: true }))
		.toMatchTextContent("progress-restart-1");
	const previous = p.getByRole("region", { name: "Previous version", exact: true });
	await expect.element(previous.getByRole("listitem")).toHaveLength(2);
	await expect.element(previous).not.toMatchTextContent("progress-old-1");
	await expect.element(p.getByTitle("Time since the restart started")).toBeVisible();
	await expect.element(p.getByRole("button", { name: /^Deploy\s*,/ })).toMatchTextContent("0/2 ready");
	await expect.element(panel("Metrics")).toMatchTextContent("0/2 ready");
});

test("settings explain that a newer stopped deployment differs from the version still serving", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	await renderProgress(f, "?env=production&tab=settings");
	await expect
		.element(
			page
				.getByRole("note")
				.filter({ hasText: "These settings are from a newer deployment which hasn’t finished rolling out." }),
		)
		.toBeVisible();
});

test("a mounted failure preview follows a newer watched problem and requests its new window", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	const f = progressFixture(DeploymentStatus.FAILED);
	f.current.status = DeploymentStatus.DEPLOYING;
	f.current.placements[0]!.status = PlacementStatus.DEPLOYING;
	const firstFailure = Math.floor(Date.now() / 1000) * 1000;
	f.current.placements[0]!.problem!.since = timestampFromMs(firstFailure);
	let latestFailure = firstFailure;
	const next = f.api.hold<WatchDeploymentResponse>();
	const end = f.api.hold<never>();
	f.api
		.on(DeploymentService, {
			async *watchDeployment(request) {
				yield await Promise.resolve({ deployment: request.deploymentId === f.current.id ? f.current : f.previous });
				if (request.deploymentId === f.current.id) yield await next.response;
				await end.response;
			},
		})
		.on(ObservabilityService, {
			queryLogs: (request) => {
				const updated =
					latestFailure > firstFailure && Number(request.params!.endTime?.seconds) * 1000 >= latestFailure;
				return {
					entries: [
						{
							timestamp: timestampFromMs(updated ? latestFailure : firstFailure),
							level: LogLevel.ERROR,
							body: updated ? "Updated failure log" : "Initial failure log",
						},
					],
				};
			},
		});
	await renderProgress(f);
	await expect.element(page.getByText("Initial failure log", { exact: true }).first()).toBeVisible();
	await vi.advanceTimersByTimeAsync(6 * 60000);
	latestFailure = Math.floor(Date.now() / 1000) * 1000;
	const updated = clone(DeploymentSchema, f.current);
	updated.placements[0]!.problem!.since = timestampFromMs(latestFailure);
	next.release(create(WatchDeploymentResponseSchema, { deployment: updated }));
	await expect.element(page.getByText("Updated failure log", { exact: true }).first()).toBeVisible();
	await expect
		.poll(() =>
			f.api
				.requests(ObservabilityService, "queryLogs")
				.some((request) => Number(request.params!.startTime?.seconds) * 1000 === latestFailure - 5 * 60000),
		)
		.toBe(true);
});

const STACK_TRACE = Array.from({ length: 12 }, (_, i) => (i === 0 ? "panic: boom" : `\tframe ${i.toString()}`)).join(
	"\n",
);

function crashLog() {
	return { timestamp: timestampFromMs(Date.now()), level: LogLevel.ERROR, body: STACK_TRACE };
}

/** The log queries in the cache, as their keys' JSON. */
function logQueryKeys(client: QueryClient): string[] {
	return client
		.getQueryCache()
		.findAll()
		.map((query) => JSON.stringify(query.queryKey, (_, v: unknown) => (typeof v === "bigint" ? v.toString() : v)))
		.filter((key) => /querylogs/i.test(key));
}

/** Answers log requests with a stack trace until `tick` moves the clock a minute, then holds every later request until the test ends. */
function holdLogsAfterTick(f: ReturnType<typeof progressFixture>) {
	const later = f.api.hold<{ entries: never[] }>();
	onTestFinished(() => {
		later.release({ entries: [] });
	});
	let ticked = false;
	f.api.on(ObservabilityService, {
		queryLogs: async () => (ticked ? await later.response : { entries: [crashLog()] }),
	});
	return async () => {
		const before = f.api.requests(ObservabilityService, "queryLogs").length;
		ticked = true;
		await vi.advanceTimersByTimeAsync(60_000);
		await expect.poll(() => f.api.requests(ObservabilityService, "queryLogs").length).toBeGreaterThan(before);
	};
}

/** Checks a failure's lines stay through a reload whose window still reaches the present: one cached query, no fixed end. */
async function expectStableThroughReload(
	f: ReturnType<typeof progressFixture>,
	queryClient: QueryClient,
	lines: Locator,
	tick: () => Promise<void>,
) {
	await expect.element(lines).toMatchTextContent("panic: boom");
	const keys = logQueryKeys(queryClient);
	await tick();
	await expect.element(lines).toMatchTextContent("panic: boom");
	await expect.element(lines).not.toMatchTextContent(/No logs|Failed to load logs|Loading/);
	expect(logQueryKeys(queryClient)).toEqual(keys);
	for (const key of keys) expect(key).not.toContain("endTime");
	const [first, ...later] = f.api.requests(ObservabilityService, "queryLogs");
	for (const request of later) expect(request.params?.startTime).toEqual(first?.params?.startTime);
}

function useFakeClock() {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
}

test("a failing rollout keeps its log lines on screen while newer lines load", async () => {
	useFakeClock();
	const f = progressFixture(DeploymentStatus.FAILED);
	f.current.status = DeploymentStatus.DEPLOYING;
	f.current.placements[0]!.status = PlacementStatus.DEPLOYING;
	f.current.placements[0]!.problem!.since = timestampFromMs(Date.now());
	const tick = holdLogsAfterTick(f);
	const { queryClient } = await renderProgress(f);
	const lines = panel("Deploy failing").getByLabelText("Last log lines", { exact: true });
	await expectStableThroughReload(f, queryClient, lines, tick);
});

test("the incident card keeps its log lines on screen while newer lines load", async () => {
	useFakeClock();
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	degradedRunning(f);
	f.current.placements[0]!.problem!.since = timestampFromMs(Date.now());
	const tick = holdLogsAfterTick(f);
	const { queryClient } = await renderProgress(f);
	await expect.element(page.getByRole("heading", { name: "Service degraded", exact: true })).toBeVisible();
	const lines = page.getByLabelText("Last log lines in us-ca-1", { exact: true });
	await expectStableThroughReload(f, queryClient, lines, tick);
});

test("a failure's log lines read as Logs table rows with their line breaks, up to eight lines each", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	f.api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: [crashLog(), { timestamp: timestampFromMs(Date.now() - 1000), level: LogLevel.WARN, body: "retrying" }],
		}),
	});
	await renderProgress(f);
	const lines = panel("Deploy failed").getByRole("table", { name: "Last log lines", exact: true });
	await expect.element(lines.getByRole("row")).toHaveLength(2);
	await expect.element(lines.getByText("Error", { exact: true })).toBeVisible();
	await expect.element(lines.getByText("Warning", { exact: true })).toBeVisible();
	const message = lines.getByText(/^panic: boom/).element();
	const style = getComputedStyle(message);
	expect(style.whiteSpace).toBe("pre-wrap");
	expect(style.webkitLineClamp).toBe("8");
	const lineHeight = parseFloat(style.lineHeight);
	expect(message.getBoundingClientRect().height).toBeGreaterThanOrEqual(7.5 * lineHeight);
	expect(message.getBoundingClientRect().height).toBeLessThanOrEqual(8.5 * lineHeight);
});

test("a log line opens its details in the Logs drawer on the same page", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	const { router } = await renderProgress(f);
	const path = router.state.location.pathname;
	const lines = panel("Deploy failed").getByRole("table", { name: "Last log lines", exact: true });
	await lines.getByText("After failure", { exact: true }).click();
	const drawer = page.getByRole("dialog");
	await expect.element(drawer).toBeVisible();
	await expect.element(drawer).toMatchTextContent("After failure");
	expect(router.state.location.pathname).toBe(path);
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer).not.toBeInTheDocument();
});

test("a building deploy opens its Build step with the live build log, and a closed step stays closed", async () => {
	const f = progressFixture(DeploymentStatus.BUILDING);
	f.current.placements[0]!.status = PlacementStatus.PENDING;
	const end = f.api.hold<never>();
	f.api.on(BuildService, {
		getBuild: () => ({
			build: {
				id: "build-1",
				resourceId: "res-0",
				status: BuildStatus.RUNNING,
				createdAt: timestampFromMs(Date.now()),
			},
		}),
	});
	f.api.on(ObservabilityService, {
		async *tailLogs() {
			yield await Promise.resolve({
				entries: [{ timestamp: timestampFromMs(Date.now()), body: "#5 RUN go build ./..." }],
				cursor: "c1",
			});
			await end.response;
		},
	});
	await renderProgress(f);
	const p = panel("Building");
	const build = p.getByRole("button", { name: /^Build\s*,/ });
	await expect.element(build).toHaveAttribute("aria-expanded", "true");
	await expect.element(p.getByText("#5 RUN go build ./...", { exact: true })).toBeVisible();
	expect(f.api.requests(ObservabilityService, "tailLogs")[0]?.params?.query).toBe("build:build-1");
	await build.click();
	await expect.element(p.getByText("#5 RUN go build ./...", { exact: true })).not.toBeInTheDocument();
	await expect.element(build).toHaveAttribute("aria-expanded", "false");
});

test("a failed build shows its log lines once, in the Build log step", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	const problem = f.current.placements[0]!.problem!;
	problem.reason = "build_failed";
	problem.message = "The Dockerfile has no FROM line.";
	problem.logsQuery = "build:build-1";
	f.api.on(BuildService, {
		getBuild: () => ({
			build: {
				id: "build-1",
				resourceId: "res-0",
				status: BuildStatus.FAILED,
				createdAt: timestampFromMs(at - 60000),
				finishedAt: timestampFromMs(at),
			},
		}),
	});
	await renderProgress(f);
	const p = panel("Deploy failed");
	await expect.element(p.getByRole("alert")).toMatchTextContent("The Dockerfile has no FROM line.");
	await expect.element(p.getByText("After failure", { exact: true })).toHaveLength(1);
	await expect.element(p.getByRole("table", { name: "Last log lines", exact: true })).not.toBeInTheDocument();
});

test("a failed build's long log ends at its error and says earlier lines are left out", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	const problem = f.current.placements[0]!.problem!;
	problem.reason = "build_failed";
	problem.logsQuery = "build:build-1";
	f.api.on(BuildService, {
		getBuild: () => ({
			build: {
				id: "build-1",
				resourceId: "res-0",
				status: BuildStatus.FAILED,
				createdAt: timestampFromMs(at - 60000),
				finishedAt: timestampFromMs(at),
			},
		}),
	});
	const written = Array.from({ length: BUILD_LOG_LIMIT + 5 }, (_, i) =>
		i === BUILD_LOG_LIMIT + 4 ? "ERROR: exit code 1" : `step ${(i + 1).toString()}`,
	);
	f.api.on(ObservabilityService, {
		queryLogs: (request) => {
			const newest = request.params!.order === LogOrder.NEWEST_FIRST;
			const ordered = newest ? written.toReversed() : written;
			return {
				entries: ordered.slice(0, BUILD_LOG_LIMIT).map((body) => ({ timestamp: timestampFromMs(at), body })),
				nextPageToken: "more",
			};
		},
	});
	await renderProgress(f);
	const p = panel("Deploy failed");
	const error = p.getByText("ERROR: exit code 1", { exact: true });
	await expect.element(error).toBeInViewport();
	await expect
		.element(p.getByText("Showing the last 1000 lines. Earlier lines are left out.", { exact: false }))
		.toBeVisible();
	await expect.element(p.getByText("step 5", { exact: true })).not.toBeInTheDocument();
	await expect.element(p.getByText("step 6", { exact: true })).toBeInTheDocument();
});

/** A deployment whose build failed just now. */
function failedBuild() {
	const f = progressFixture(DeploymentStatus.FAILED);
	const problem = f.current.placements[0]!.problem!;
	problem.reason = "build_failed";
	problem.logsQuery = "build:build-1";
	const finishedMs = Date.now();
	f.api.on(BuildService, {
		getBuild: () => ({
			build: {
				id: "build-1",
				resourceId: "res-0",
				status: BuildStatus.FAILED,
				createdAt: timestampFromMs(finishedMs - 60000),
				finishedAt: timestampFromMs(finishedMs),
			},
		}),
	});
	return f;
}

test("a failed build's log gets the lines that arrive after it finishes", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	const f = failedBuild();
	const written = ["step 1"];
	f.api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: written.map((body) => ({ timestamp: timestampFromMs(Date.now()), body })).toReversed(),
		}),
	});
	await renderProgress(f);
	const p = panel("Deploy failed");
	await expect.element(p.getByText("step 1", { exact: true })).toBeVisible();
	written.push("ERROR: exit code 1");
	await vi.advanceTimersByTimeAsync(15_000);
	await expect.element(p.getByText("ERROR: exit code 1", { exact: true })).toBeVisible();
});

test("a restarting replica shows its state and restart count as separate chips", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	const replica = f.current.placements[0]!.replicas[0]!;
	replica.restarts = 2;
	replica.detail = "";
	await renderProgress(f);
	const current = panel("Deploy failed").getByRole("region", { name: "New version", exact: true });
	await expect.element(current.getByText("Failing", { exact: true })).toBeVisible();
	await expect.element(current.getByText("2 restarts", { exact: true })).toBeVisible();
});

test("a multi-region deploy opens the region still rolling out", async () => {
	const f = progressFixture();
	const east = "us-va-1";
	const done = f.current.placements[0]!;
	done.status = PlacementStatus.RUNNING;
	f.current.placements.push({
		...done,
		region: east,
		status: PlacementStatus.DEPLOYING,
		replicas: [{ ...done.replicas[0]!, name: "progress-east-1", uid: "east-1" }],
	});
	const regions = f.resource.environmentStatuses[0]!.regions;
	regions.push({ ...regions[0]!, region: east, placementStatus: PlacementStatus.DEPLOYING });
	const spec = f.current.spec!.spec;
	if (spec.case !== "service") throw new Error("Expected service");
	spec.value.regions[east] = spec.value.regions[REGION]!;
	await renderProgress(f);
	const p = panel("Deploying");
	const lanes = p.getByRole("list", { name: "Regions", exact: true }).getByRole("listitem");
	await expect.element(lanes).toHaveLength(2);
	await expect.element(p.getByRole("button", { name: /^Deploy\s*,/ }).nth(1)).toHaveAttribute("aria-expanded", "true");
	await expect
		.element(p.getByRole("button", { name: /^Deploy\s*,/ }).first())
		.toHaveAttribute("aria-expanded", "false");
	await expect.element(p.getByText("progress-east-1", { exact: true })).toBeVisible();
});

test("an auto-opened region is the one the card describes", async () => {
	const f = progressFixture();
	const east = "us-va-1";
	const west = f.current.placements[0]!;
	west.status = PlacementStatus.RUNNING;
	f.current.placements.push({
		...west,
		region: east,
		status: PlacementStatus.DEPLOYING,
		problem: create(ProblemSchema, {
			reason: "restarting",
			message: "A replica keeps restarting. Check its logs.",
			detail: "exit 1",
			replicaName: "progress-east-1",
			logsQuery: "replica:progress-east-1",
		}),
		replicas: [{ ...west.replicas[0]!, name: "progress-east-1", uid: "east-1" }],
	});
	const regions = f.resource.environmentStatuses[0]!.regions;
	regions[0]!.replicas = [];
	regions.push({ ...regions[0]!, region: east, placementStatus: PlacementStatus.DEPLOYING, replicas: west.replicas });
	const spec = f.current.spec!.spec;
	if (spec.case !== "service") throw new Error("Expected service");
	spec.value.regions[east] = spec.value.regions[REGION]!;
	await renderProgress(f);
	const p = panel("Deploy failing");
	await expect.element(p.getByText("progress-east-1", { exact: true })).toBeVisible();
	await expect.element(p.getByRole("alert")).toMatchTextContent("v1 is still serving on 1 replica.");
});

/** The failed deployment as a resource's first: no earlier deployment, no replicas of an earlier version. */
function firstDeploy(f: ReturnType<typeof progressFixture>) {
	const placement = f.current.placements[0]!;
	placement.previousDeploymentId = "";
	placement.replicas = placement.replicas.filter((r) => r.placementRevision === 2n);
	const replica = placement.replicas[0]!;
	replica.state = "Stopped";
	replica.detail = "";
	const region = f.resource.environmentStatuses[0]!.regions[0]!;
	region.replicas = placement.replicas;
	region.servingDeploymentId = "";
	region.lastGoodDeploymentId = "";
	region.status = ResourceStatus.UNAVAILABLE;
	f.api.on(DeploymentService, { listDeployments: () => ({ deployments: [f.current], totalCount: 1 }) });
}

test("a first deploy's replicas carry no version headings", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	firstDeploy(f);
	await renderProgress(f);
	const p = panel("Deploy failed");
	await expect.element(p.getByText("progress-new-1", { exact: true })).toBeVisible();
	await expect.element(p.getByRole("heading", { name: "New version", exact: true })).not.toBeInTheDocument();
	await expect.element(p.getByRole("heading", { name: "Previous version", exact: true })).not.toBeInTheDocument();
});

test("a failure stays in its failed card once the card's linger time has passed, instead of switching to the region problem", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	firstDeploy(f);
	await renderProgress(f);
	await expect.element(panel("Deploy failed")).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Service unavailable", exact: true })).not.toBeInTheDocument();
});

test("identical consecutive log lines fold into one row with a repeat count", async () => {
	const f = progressFixture(DeploymentStatus.FAILED);
	f.api.on(ObservabilityService, {
		queryLogs: () => ({
			nextPageToken: "more",
			entries: [0, 1, 2, 3].map((i) => ({
				timestamp: timestampFromMs(at + i * 1000),
				level: LogLevel.ERROR,
				body: "panic: boom",
			})),
		}),
	});
	await renderProgress(f);
	const lines = panel("Deploy failed").getByRole("table", { name: "Last log lines", exact: true });
	await expect.element(lines).toMatchTextContent("Repeated 4+ times");
	await expect.element(lines.getByText("panic: boom", { exact: true })).toHaveLength(1);
});

test("a failed deployment whose cluster stopped reporting gives way to the region's own problem", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	const region = f.resource.environmentStatuses[0]!.regions[0]!;
	region.status = ResourceStatus.UNKNOWN;
	region.message = "the cluster running this region has stopped reporting";
	await renderProgress(f);
	await expect.element(page.getByRole("heading", { name: "Not reporting", exact: true })).toBeVisible();
	await expect.element(panel("Deploy failed")).not.toBeInTheDocument();
});

test("a second deploy that crashes while the first serves keeps its failed card, and dismissing it shows the problem", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	await renderProgress(f);
	const p = panel("Deploy failed");
	await expect.element(p.getByText("v1 is still serving on 1 replica.", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Service degraded", exact: true })).not.toBeInTheDocument();
	await p.getByRole("button", { name: "Dismiss", exact: true }).click();
	await expect.element(p).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { name: "Service degraded", exact: true })).toBeVisible();
});

test("a failed deployment in one region and a degraded service in another both show", async () => {
	const f = progressFixture(DeploymentStatus.FAILED, { historical: true });
	const other = "us-va-1";
	f.previous.placements.push(
		create(DeploymentPlacementSchema, { region: other, live: true, status: PlacementStatus.RUNNING }),
	);
	f.resource.environmentStatuses[0]!.regions.push(
		create(RegionStatusSchema, {
			region: other,
			deploymentId: f.previous.id,
			servingDeploymentId: f.previous.id,
			status: ResourceStatus.DEGRADED,
			problemSeverity: ProblemSeverity.ERROR,
			message: "Replicas answer slowly",
			placementStatus: PlacementStatus.RUNNING,
			desiredReplicas: 1,
			readyReplicas: 1,
		}),
	);
	await renderProgress(f);
	await expect.element(panel("Deploy failed")).toBeVisible();
	await expect.element(page.getByText("Replicas answer slowly", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: /^Service /, level: 2 })).toHaveLength(1);
});
