import { clone, create } from "@bufbuild/protobuf";
import { BuildSourceSchema, DeploymentSpecSchema, type DeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";

import { getServiceSpec, specForRegions } from "@/lib/deployment-utils";
import { BUILD_OUTPUT_TYPE } from "@/lib/github-source";

import type { RegionView } from "./model";
import { currentSources } from "./redeploy";

/** The deployment spec with its image replaced by the output of a build. */
export function specWithBuild(spec: DeploymentSpec, buildId: string): DeploymentSpec {
	const next = clone(DeploymentSpecSchema, spec);
	if (next.spec.case === "service") {
		next.spec.value.build = create(BuildSourceSchema, { type: BUILD_OUTPUT_TYPE, buildId });
	}
	return next;
}

export interface BuildDeploy {
	regions: string[];
	spec: DeploymentSpec;
}

/** One deployment of the build for each group of regions running the same deployment now. */
export function planBuildDeploys(regions: readonly RegionView[], buildId: string): BuildDeploy[] {
	return currentSources(regions).flatMap(({ deployment, regions: names }) => {
		if (deployment.spec === undefined || getServiceSpec(deployment) === undefined) return [];
		return [{ regions: names, spec: specForRegions(specWithBuild(deployment.spec, buildId), names) }];
	});
}
