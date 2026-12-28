import { clone, create } from "@bufbuild/protobuf";
import { BuildSourceSchema, DeploymentSpecSchema, type DeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";

import type { ResourceEnvironment } from "@gen/loco/resource/v1/resource_pb";

import { specForRegions } from "@/lib/deployment-utils";
import { BUILD_OUTPUT_TYPE } from "@/lib/github-source";

import type { RegionView } from "./model";
import { currentSources } from "./redeploy";

/** The deployment spec with its image replaced by the output of a build. */
export function specWithBuild(spec: DeploymentSpec, buildId: string): DeploymentSpec {
	const next = clone(DeploymentSpecSchema, spec);
	const build = create(BuildSourceSchema, { type: BUILD_OUTPUT_TYPE, buildId });
	if (next.spec.case === "service") next.spec.value.build = build;
	if (next.spec.case === "job") {
		// A job version takes the schedule, limits and sizes left unset here from the job's configuration.
		const { env, command, args } = next.spec.value;
		return create(DeploymentSpecSchema, { spec: { case: "job", value: { build, env, command, args } } });
	}
	return next;
}

/**
 * The deployment of a build where nothing runs: the stored variables, command and args, in every region
 * the environment enables.
 */
export function specFromRun({ spec, run }: ResourceEnvironment, buildId: string): DeploymentSpec {
	const build = create(BuildSourceSchema, { type: BUILD_OUTPUT_TYPE, buildId });
	const value = { build, env: run?.env ?? {}, command: run?.command ?? [], args: run?.args ?? [] };
	if (spec?.spec.case === "job") return create(DeploymentSpecSchema, { spec: { case: "job", value } });
	const port = spec?.spec.case === "service" ? spec.spec.value.routing?.port : undefined;
	return create(DeploymentSpecSchema, {
		spec: { case: "service", value: { ...value, ...(port === undefined ? {} : { port }) } },
	});
}

export interface BuildDeploy {
	regions: string[];
	spec: DeploymentSpec;
}

/** One deployment of the build for each group of regions running the same deployment now. */
export function planBuildDeploys(regions: readonly RegionView[], buildId: string): BuildDeploy[] {
	return currentSources(regions).flatMap(({ deployment, regions: names }) => {
		if (deployment.spec === undefined) return [];
		return [{ regions: names, spec: specForRegions(specWithBuild(deployment.spec, buildId), names) }];
	});
}
