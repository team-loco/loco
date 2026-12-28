import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { equals } from "@bufbuild/protobuf";
import { useRef, useState } from "react";
import { BuildService, type Build } from "@gen/loco/build/v1/build_pb";
import { listBuilds } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { DeploymentService, DeploymentSpecSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService, type ResourceEnvironment } from "@gen/loco/resource/v1/resource_pb";

import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { getErrorMessage } from "@/lib/error-handler";
import { shortSha } from "@/lib/github-source";
import { resourceConfiguration } from "@/lib/resource-regions";
import { toast } from "@/lib/toast";

import { isBuildDead } from "./builds";
import { planBuildDeploys, specFromRun, type BuildDeploy } from "./deploy-source";
import type { RegionView } from "./model";
import { currentSources } from "./redeploy";

const UP_TO_DATE_TEXT = "Already on the latest commit";

/** A planned deployment with the idempotency key every attempt to create it sends. */
type KeyedDeploy = BuildDeploy & { idempotencyKey: string };

interface Progress {
	/** The build already created; a retry deploys it instead of building again. */
	build: Build | undefined;
	/** The deployments still to create for that build. */
	remaining: KeyedDeploy[];
	failure: string | null;
}

const START: Progress = { build: undefined, remaining: [], failure: null };

/**
 * Builds the saved branch and deploys the result to the regions that run the service or job now, or to
 * every enabled region when nothing runs.
 */
export function useDeployLatest(workspaceId: string, resourceId: string, environmentId: string, regions: RegionView[]) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const runningRef = useRef(false);
	const [pending, setPending] = useState(false);
	const [progress, setProgress] = useState<Progress>(START);

	const deployLatest = async (): Promise<boolean> => {
		if (runningRef.current) return false;
		runningRef.current = true;
		setPending(true);
		try {
			let { build, remaining } = progress;
			try {
				const builds = createClient(BuildService, transport);
				if (build !== undefined && isBuildDead((await builds.getBuild({ buildId: build.id })).build)) {
					build = undefined;
				}
				// Where nothing runs there is no deployment to copy, so the stored settings are deployed. A retry
				// reads them again: a save may have changed them since.
				let stored: ResourceEnvironment | undefined;
				const fromStored = build === undefined || remaining.every((planned) => planned.regions.length === 0);
				if (fromStored && currentSources(regions).length === 0) {
					const resources = createClient(ResourceService, transport);
					const { resource } = await resources.getResource({ key: { case: "resourceId", value: resourceId } });
					stored = resource === undefined ? undefined : resourceConfiguration(resource, environmentId);
					if (stored === undefined) throw new Error("It has no configuration in this environment");
				}
				if (build === undefined) {
					({ build } = await builds.createGitHubBuild({ resourceId, environmentId }));
					if (build === undefined) throw new Error("The API returned no build");
					const targets =
						stored === undefined
							? planBuildDeploys(regions, build.id)
							: [{ regions: [], spec: specFromRun(stored, build.id) }];
					remaining = targets.map((planned) => ({ ...planned, idempotencyKey: crypto.randomUUID() }));
				} else if (stored !== undefined) {
					const spec = specFromRun(stored, build.id);
					const [sent] = remaining;
					// Unchanged settings keep the key, so an earlier request that did arrive is not repeated.
					const same = sent !== undefined && equals(DeploymentSpecSchema, sent.spec, spec);
					remaining = [{ regions: [], spec, idempotencyKey: same ? sent.idempotencyKey : crypto.randomUUID() }];
				}
			} catch (err) {
				if (err instanceof ConnectError && err.code === Code.AlreadyExists) {
					setProgress(START);
					toast.info(UP_TO_DATE_TEXT);
					return false;
				}
				const action = build === undefined ? "start the build" : "retry the deployment";
				const reason = getErrorMessage(err, "Failed");
				setProgress({ build, remaining, failure: `Couldn't ${action}: ${reason}` });
				return false;
			}
			const label = `Build ${shortSha(build.gitCommit ?? build.id)}`;
			if (remaining.length === 0) {
				setProgress({
					build,
					remaining,
					failure: `${label} started, but no deployment is running to replace.`,
				});
				return false;
			}
			const failed: KeyedDeploy[] = [];
			const messages: string[] = [];
			for (const planned of remaining) {
				try {
					await createClient(DeploymentService, transport).createDeployment({
						resourceId,
						environmentId,
						regions: planned.regions,
						spec: planned.spec,
						idempotencyKey: planned.idempotencyKey,
					});
				} catch (err) {
					failed.push(planned);
					const reason = getErrorMessage(err, "Couldn't create the deployment");
					messages.push(planned.regions.length === 0 ? reason : `${planned.regions.join(", ")}: ${reason}`);
				}
			}
			void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
			void queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: listBuilds, cardinality: undefined }),
			});
			if (failed.length === 0) {
				setProgress(START);
				return true;
			}
			setProgress({
				build,
				remaining: failed,
				failure: `${label} started, but its deployment failed. ${messages.join(" ")}`,
			});
			return false;
		} finally {
			runningRef.current = false;
			setPending(false);
		}
	};

	return {
		deployLatest,
		pending,
		failure: progress.failure,
		/** A build exists and only its deployment is left to retry. */
		retrying: progress.build !== undefined,
	};
}
