import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { DeploymentStatus, PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { type Build, BuildSchema, BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { create } from "@bufbuild/protobuf";
import { useState } from "react";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { FakeApi, renderApp } from "../fixture";
import { BuildLog } from "@/pages/resource/BuildsTable";
import { BUILD_LOG_LIMIT } from "@/pages/resource/useBuilds";
import { progressFixture, renderProgress } from "./progress-fixture";

const panel = (name: string) => page.getByRole("region", { name, exact: true });
const line = (body: string) => ({ timestamp: timestampFromMs(Date.now()), body });

const runningBuild = () =>
	create(BuildSchema, {
		id: "build-1",
		resourceId: "res-0",
		status: BuildStatus.RUNNING,
		createdAt: timestampFromMs(Date.now()),
	});

test("reopening a running build's log shows its lines at once and resumes the stream from its cursor", async () => {
	const f = progressFixture(DeploymentStatus.DEPLOYING);
	f.api.on(BuildService, { getBuild: () => ({ build: runningBuild() }) });
	const resumed = Promise.withResolvers<void>();
	f.api.on(ObservabilityService, {
		async *tailLogs(request, { signal }) {
			if (request.params?.cursor === "") {
				yield { entries: [line("line 1"), line("line 2")], cursor: "after-2" };
			} else {
				await resumed.promise;
				yield { entries: [line("line 3")], cursor: "after-3" };
			}
			await new Promise((resolve) => {
				signal.addEventListener("abort", resolve);
			});
		},
	});
	await renderProgress(f);
	const p = panel("Deploying");
	const build = p.getByRole("button", { name: /^Build\s*,/ });
	await build.click();
	await expect.element(p.getByText("line 2", { exact: true })).toBeVisible();

	await build.click();
	await expect.element(p.getByText("line 1", { exact: true })).not.toBeInTheDocument();
	await build.click();
	await expect.element(p.getByText("line 2", { exact: true })).toBeVisible();
	expect(p.getByText("line 1", { exact: true }).elements()).toHaveLength(1);
	const requests = f.api.requests(ObservabilityService, "tailLogs");
	await expect.poll(() => requests.length).toBe(2);
	expect(requests[0]?.params?.startTime).toBeDefined();
	expect(requests[1]?.params?.cursor).toBe("after-2");
	expect(requests[1]?.params?.startTime).toBeUndefined();

	resumed.resolve();
	await expect.element(p.getByText("line 3", { exact: true })).toBeVisible();
	expect(p.getByText("line 1", { exact: true }).elements()).toHaveLength(1);
	expect(p.getByText("line 2", { exact: true }).elements()).toHaveLength(1);
});

function TwoViews({ build }: { build: Build }) {
	const [second, setSecond] = useState(true);
	return (
		<>
			<button
				type="button"
				onClick={() => {
					setSecond(!second);
				}}
			>
				Toggle second view
			</button>
			<section aria-label="first">
				<BuildLog build={build} workspaceId="ws-1" />
			</section>
			{second && (
				<section aria-label="second">
					<BuildLog build={build} workspaceId="ws-1" />
				</section>
			)}
		</>
	);
}

test("every view of a running build reads one stream", async () => {
	const more = Promise.withResolvers<void>();
	const api = new FakeApi().on(ObservabilityService, {
		async *tailLogs(_request, { signal }) {
			yield { entries: [line("line 1")], cursor: "after-1" };
			await more.promise;
			yield { entries: [line("line 2")], cursor: "after-2" };
			await new Promise((resolve) => {
				signal.addEventListener("abort", resolve);
			});
		},
	});
	await renderApp(<TwoViews build={runningBuild()} />, { api });
	const first = page.getByRole("region", { name: "first" });
	const second = page.getByRole("region", { name: "second" });
	await expect.element(first.getByText("line 1", { exact: true })).toBeVisible();
	await expect.element(second.getByText("line 1", { exact: true })).toBeVisible();

	await page.getByRole("button", { name: "Toggle second view" }).click();
	await expect.element(second).not.toBeInTheDocument();
	more.resolve();
	await expect.element(first.getByText("line 2", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Toggle second view" }).click();
	await expect.element(second.getByText("line 2", { exact: true })).toBeVisible();
	expect(api.requests(ObservabilityService, "tailLogs")).toHaveLength(1);
});

test("a running build's log stops its stream once it holds the line limit", async () => {
	let stopped = false;
	const api = new FakeApi().on(ObservabilityService, {
		async *tailLogs(_request, { signal }) {
			signal.addEventListener("abort", () => {
				stopped = true;
			});
			const lines = Array.from({ length: BUILD_LOG_LIMIT + 1 }, (_, i) => line(`line ${(i + 1).toString()}`));
			yield { entries: lines, cursor: "full" };
			await new Promise((resolve) => {
				signal.addEventListener("abort", resolve);
			});
		},
	});
	await renderApp(<BuildLog build={runningBuild()} workspaceId="ws-1" />, { api });
	await expect.element(page.getByText(/^Showing the first 1000 lines/)).toBeVisible();
	await expect.element(page.getByText(`line ${BUILD_LOG_LIMIT.toString()}`, { exact: true })).toBeInTheDocument();
	await expect
		.element(page.getByText(`line ${(BUILD_LOG_LIMIT + 1).toString()}`, { exact: true }))
		.not.toBeInTheDocument();
	await expect.poll(() => stopped).toBe(true);
});

test("a finished build's log cut short of the line limit says how many lines it shows", async () => {
	const api = new FakeApi().on(ObservabilityService, {
		queryLogs: () => ({ entries: [line("line 1"), line("line 2")], nextPageToken: "more" }),
	});
	const build = create(BuildSchema, {
		...runningBuild(),
		status: BuildStatus.SUCCEEDED,
		finishedAt: timestampFromMs(Date.now()),
	});
	await renderApp(<BuildLog build={build} workspaceId="ws-1" />, { api });
	await expect
		.element(page.getByText("Showing the first 2 lines. Open in Logs for the rest.", { exact: true }))
		.toBeVisible();
});

test("the build stage stays above the build log once its lines arrive", async () => {
	const f = progressFixture(DeploymentStatus.BUILDING);
	f.current.placements[0]!.status = PlacementStatus.PENDING;
	f.api.on(BuildService, {
		getBuild: () => ({
			build: {
				id: "build-1",
				resourceId: "res-0",
				status: BuildStatus.RUNNING,
				stage: "Push",
				createdAt: timestampFromMs(Date.now()),
			},
		}),
	});
	const first = Promise.withResolvers<void>();
	f.api.on(ObservabilityService, {
		async *tailLogs() {
			await first.promise;
			yield { entries: [line("#1 RUN go build")], cursor: "c1" };
			await new Promise(() => undefined);
		},
	});
	await renderProgress(f);
	const p = panel("Building");
	await expect.element(p.getByText("Pushing the image", { exact: true })).toBeVisible();
	first.resolve();
	await expect.element(p.getByText("#1 RUN go build", { exact: true })).toBeVisible();
	await expect.element(p.getByText("Pushing the image", { exact: true })).toBeVisible();
});
