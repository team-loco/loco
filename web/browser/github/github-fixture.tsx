import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildSchema, BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import {
	GitHubService,
	GitHubUnavailableSchema,
	InstallationSchema,
	RepositorySchema,
	SourceSchema,
	type Source,
} from "@gen/loco/github/v1/github_pb";

import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import type { RegionView } from "@/pages/resource/model";
import { DeployLatest } from "@/pages/resource/DeployLatest";
import { SourceSection } from "@/pages/resource/SourceSection";
import { FakeApi, renderApp } from "../fixture";
import { settingsFixture, WEST } from "../settings/settings-fixture";

export const COMMIT = "0123456789abcdef0123456789abcdef01234567";

export const SAVED: Source = create(SourceSchema, {
	repository: "acme/web",
	branch: "main",
	folder: ".",
	autoDeploy: true,
});

export function unavailable() {
	return new ConnectError("GitHub is not configured", Code.FailedPrecondition, undefined, [
		{ desc: GitHubUnavailableSchema, value: create(GitHubUnavailableSchema) },
	]);
}

export function githubApi(
	options: {
		source?: Source | undefined;
		installations?: string[];
		builds?: ReturnType<typeof githubBuild>[];
		configured?: boolean;
		/** The caller's access to the organization; writers can connect accounts. */
		orgScope?: Scope;
	} = {},
) {
	const state = { source: "source" in options ? options.source : SAVED, revision: 3n };
	const installations = (options.installations ?? ["acme"]).map((login, i) =>
		create(InstallationSchema, {
			id: BigInt(i + 7),
			accountLogin: login,
			createdAt: timestampFromMs(Date.UTC(2026, 10, 3)),
		}),
	);
	const api = new FakeApi().on(GitHubService, {
		listInstallations: () => ({ installations, configured: options.configured ?? true }),
		listRepositories: () => ({
			repositories: [
				create(RepositorySchema, { fullName: "acme/web", defaultBranch: "main", installationId: 7n }),
				create(RepositorySchema, { fullName: "acme/api", defaultBranch: "trunk", private: true, installationId: 7n }),
			],
		}),
		listBranches: () => ({ branches: ["main", "dev"] }),
		getSource: () => ({ source: state.source, revision: state.revision }),
		setSource: (request) => {
			state.source = create(SourceSchema, {
				repository: request.repository,
				branch: request.branch,
				folder: request.folder,
				dockerfilePath: request.dockerfilePath,
				autoDeploy: request.autoDeploy ?? state.source?.autoDeploy ?? true,
			});
			state.revision += 1n;
			return { source: state.source, revision: state.revision };
		},
		deleteSource: () => {
			state.source = undefined;
			state.revision += 1n;
			return { revision: state.revision };
		},
	});
	api.on(BuildService, {
		listBuilds: () => ({ builds: options.builds ?? [] }),
		getBuild: () => ({ build: githubBuild() }),
	});
	api.on(TokenService, {
		getScopes: () => ({
			scopes: [{ entityType: EntityType.ORGANIZATION, entityId: "org-1", scope: options.orgScope ?? Scope.WRITE }],
		}),
	});
	return { api, state };
}

export function githubBuild(status = BuildStatus.SUCCEEDED) {
	return create(BuildSchema, {
		id: "build-1",
		resourceId: "res-1",
		status,
		sourceType: "github",
		gitCommit: COMMIT,
		gitBranch: "main",
		gitCommitMessage: "Fix the login redirect",
		createdAt: timestampFromMs(Date.now() - 60_000),
	});
}

/** Region views of the settings fixture's running deployment. */
export function runningRegions(running = true): RegionView[] {
	if (!running) return [];
	const { state } = settingsFixture();
	const current = state.deployments[0]!;
	return [{ name: WEST, status: undefined, history: [current], current, serving: current, lastGood: current }];
}

export async function renderSource(
	api: FakeApi,
	{
		canWrite = true,
		running = true,
		managed = false,
		route = "/",
	}: { canWrite?: boolean; running?: boolean; managed?: boolean; route?: string } = {},
) {
	return await renderApp(
		<>
			<DeployLatest
				workspaceId="ws-1"
				resourceId="res-1"
				environmentId="env-1"
				regions={runningRegions(running)}
				canWrite={canWrite}
			/>
			<SourceSection
				noun="service"
				orgId="org-1"
				workspaceId="ws-1"
				resourceId="res-1"
				environmentId="env-1"
				canWrite={canWrite}
				managed={managed}
			/>
		</>,
		{ api, route },
	);
}

export { BuildService, DeploymentService, GitHubService };
