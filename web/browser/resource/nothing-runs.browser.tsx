import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { BuildSchema, BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { DeploymentSchema, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService, SourceSchema } from "@gen/loco/github/v1/github_pb";
import { RunSettingsSchema } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { DIGEST, WEST, renderResource, settingsFixture } from "../settings/settings-fixture";

const OVERVIEW = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const IMAGE = `registry.example.com/echo:1@${DIGEST}`;
const BUILD_STARTED = Date.UTC(2026, 0, 2, 3, 4);

const BUILD_FAILED = "The build failed. Check the build logs for details.";
const DETAIL = "download the source from GitHub: 404 Not Found";

interface Past {
	status: DeploymentStatus;
	live?: boolean;
	buildFailed?: boolean;
}

/** A service that runs nowhere, with its past deployments newest first, and what is stored to run. */
function idleFixture({
	past = [],
	stored,
	build,
	repository = false,
}: {
	past?: Past[];
	stored?: "image" | "build";
	build?: BuildStatus;
	repository?: boolean;
} = {}) {
	const fixture = settingsFixture({ deployed: false });
	const configuration = fixture.state.resource.environments[0]!;
	const source =
		stored === "build" ? { type: "dockerfile", image: IMAGE, buildId: "build-1" } : { type: "image", image: IMAGE };
	if (stored !== undefined) configuration.run = create(RunSettingsSchema, { build: source });
	fixture.state.deployments = past.map(({ status, buildFailed, live = false }, index) =>
		create(DeploymentSchema, {
			id: `dep-${index.toString()}`,
			resourceId: "res-1",
			environmentId: "env-1",
			status,
			createdAt: timestampFromMs(Date.now() - (index + 1) * 3_600_000),
			spec: {
				spec: {
					case: "service",
					value: { build: source, observability: { injectOtel: true, traceSampling: 100 } },
				},
			},
			// A failed build and a canceled or removed deployment leave no live placement; a build in progress keeps one.
			placements: [
				{
					region: WEST,
					live,
					...(buildFailed === true
						? { problem: { reason: "build_failed", message: BUILD_FAILED, detail: DETAIL } }
						: {}),
				},
			],
		}),
	);
	fixture.api.on(BuildService, {
		getBuild: () => ({
			build: create(BuildSchema, {
				id: "build-1",
				status: build ?? BuildStatus.SUCCEEDED,
				createdAt: timestampFromMs(BUILD_STARTED),
				finishedAt: timestampFromMs(BUILD_STARTED + 60_000),
			}),
		}),
		listBuilds: () => ({}),
	});
	if (repository)
		fixture.api.on(GitHubService, {
			getSource: () => ({
				revision: 1n,
				source: create(SourceSchema, { repository: "acme/shop", branch: "main" }),
			}),
		});
	return fixture;
}

const card = () => document.querySelector('[data-slot="empty-state"]')?.textContent ?? "";
const button = (name: string) => page.getByRole("button", { name, exact: true });
const badge = () => page.getByText("Not deployed", { exact: true });

test("a service never deployed and with nothing stored points to loco deploy", async () => {
	await renderResource(idleFixture(), { route: OVERVIEW });

	await expect.poll(card).toBe("Not deployed yetRun loco deploy to deploy it.");
	await expect.element(badge()).toBeVisible();
	await expect.element(page.getByText("Pending", { exact: true })).not.toBeInTheDocument();
});

test("a service never deployed with a stored image offers to deploy it", async () => {
	await renderResource(idleFixture({ stored: "image" }), { route: OVERVIEW });

	await expect.poll(card).toBe("Not deployed yetDeploy it here, or run loco deploy.Deploy");
});

test("a first deployment whose build failed offers Deploy latest for a repository", async () => {
	const fixture = idleFixture({
		past: [{ status: DeploymentStatus.FAILED, buildFailed: true }],
		stored: "build",
		build: BuildStatus.FAILED,
		repository: true,
	});
	await renderResource(fixture, { route: OVERVIEW });

	await expect
		.poll(card)
		.toBe(
			`The first deployment failed${BUILD_FAILED}${DETAIL}Use Deploy latest below, or run loco deploy.View build logs`,
		);
	await expect.element(badge()).toBeVisible();
	const link = page.getByRole("link", { name: /^View build logs/ });
	await expect
		.poll(() => link.element().getAttribute("href"))
		.toBe(
			`/org/org-1/wks/ws-1/observability?view=logs&from=${BUILD_STARTED - 300_000}&to=${BUILD_STARTED + 360_000}&q=build:build-1`,
		);
	await expect.element(button("Deploy")).not.toBeInTheDocument();
	await expect.element(button("Deploy latest")).toBeVisible();
});

test("a failed build of uploaded source offers no button", async () => {
	await renderResource(
		idleFixture({
			past: [{ status: DeploymentStatus.FAILED, buildFailed: true }],
			stored: "build",
			build: BuildStatus.FAILED,
		}),
		{ route: OVERVIEW },
	);

	await expect
		.poll(card)
		.toBe(`The first deployment failed${BUILD_FAILED}${DETAIL}Run loco deploy to try again.View build logs`);
	await expect.element(button("Deploy")).not.toBeInTheDocument();
	await expect.element(button("Deploy latest")).not.toBeInTheDocument();
});

test("a later failed build says the last deployment failed", async () => {
	await renderResource(
		idleFixture({
			past: [{ status: DeploymentStatus.FAILED, buildFailed: true }, { status: DeploymentStatus.CANCELED }],
			stored: "build",
			build: BuildStatus.FAILED,
		}),
		{ route: OVERVIEW },
	);

	await expect
		.poll(card)
		.toBe(`The last deployment failed${BUILD_FAILED}${DETAIL}Run loco deploy to try again.View build logs`);
});

test("a service whose deployments were removed is not running, and deploys the stored image", async () => {
	await renderResource(idleFixture({ past: [{ status: DeploymentStatus.CANCELED }], stored: "image" }), {
		route: OVERVIEW,
	});

	await expect.poll(card).toBe("Not runningDeploy it here, or run loco deploy.Deploy");
});

test("a canceled deployment of a canceled build offers no deploy of it", async () => {
	await renderResource(
		idleFixture({ past: [{ status: DeploymentStatus.CANCELED }], stored: "build", build: BuildStatus.CANCELED }),
		{ route: OVERVIEW },
	);

	await expect.poll(card).toBe("Not runningRun loco deploy to deploy it.");
});

test("a stored build that succeeded deploys from the card", async () => {
	await renderResource(idleFixture({ stored: "build", build: BuildStatus.SUCCEEDED }), { route: OVERVIEW });

	await expect.element(button("Deploy")).toBeEnabled();
});

test("a build that cannot be read offers no deploy and says why", async () => {
	const fixture = idleFixture({ stored: "build" });
	fixture.api.on(BuildService, {
		getBuild: () => {
			throw new ConnectError("database unavailable", Code.Unavailable);
		},
	});
	await renderResource(fixture, { route: OVERVIEW });

	await expect.element(page.getByText("Couldn’t check how to deploy", { exact: false })).toBeVisible();
	await expect.element(page.getByText("to deploy it.", { exact: false })).not.toBeInTheDocument();
	await expect.element(button("Deploy")).not.toBeInTheDocument();
});

test("a read-only viewer gets no deploy button", async () => {
	await renderResource(idleFixture({ stored: "image" }), { route: OVERVIEW, scope: Scope.READ });

	await expect.poll(card).toBe("Not deployed yetDeploying it needs write access.");
	await expect.element(button("Deploy")).not.toBeInTheDocument();
});

test("a first deployment that is building shows no card", async () => {
	await renderResource(idleFixture({ past: [{ status: DeploymentStatus.BUILDING, live: true }], stored: "build" }), {
		route: OVERVIEW,
	});

	await expect.element(page.getByText("first starts", { exact: false })).toBeVisible();
	expect(document.querySelector('[data-slot="empty-state"]')?.textContent ?? "").not.toContain("Not ");
});

test("a stored build that history pruning deleted offers no deploy of it", async () => {
	const fixture = idleFixture({ past: [{ status: DeploymentStatus.CANCELED }], stored: "build" });
	fixture.api.on(BuildService, {
		getBuild: () => {
			throw new ConnectError("build not found", Code.NotFound);
		},
	});
	await renderResource(fixture, { route: OVERVIEW });

	await expect.poll(card).toBe("Not runningRun loco deploy to deploy it.");
});
