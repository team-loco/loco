import type { DescMethodUnary } from "@bufbuild/protobuf";
import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";

type WorkspaceMethods = typeof ObservabilityService.method;
type AdminMethods = typeof ObservabilityAdminService.method;
type UnaryMethod = Exclude<keyof AdminMethods, "tailLogs">;

interface ObservabilityScope {
	workspaceId: string;
	environmentId: string;
	/** Reads Loco's own telemetry, which has no workspace or environment. */
	installation?: boolean | undefined;
}

interface RequestScope extends ObservabilityScope {
	resourceIds: string[];
	/** Reads every environment of the workspace. */
	allEnvironments?: boolean | undefined;
}

/** Whether a query can run: the installation scope needs no workspace or environment. */
export function scopeReady(scope: ObservabilityScope, anyEnvironment = false): boolean {
	if (scope.installation === true) return true;
	return scope.workspaceId !== "" && (anyEnvironment || scope.environmentId !== "");
}

/** The service that reads the scope's telemetry. */
export function observabilityService(scope: Pick<ObservabilityScope, "installation">) {
	return scope.installation === true ? ObservabilityAdminService : ObservabilityService;
}

/** The scope's method called name; the two services' methods return the same response. */
export function observabilityMethod<M extends UnaryMethod>(
	scope: Pick<ObservabilityScope, "installation">,
	name: M,
): DescMethodUnary<WorkspaceMethods[M]["input"] | AdminMethods[M]["input"], WorkspaceMethods[M]["output"]> {
	return observabilityService(scope).method[name];
}

/**
 * The request that runs params in scope. A workspace request names its scope beside the params; an
 * installation request carries the params alone.
 */
export function scopedRequest<P>(scope: RequestScope, params: P) {
	if (scope.installation === true) return { params };
	const environmentId = scope.allEnvironments === true ? "" : scope.environmentId;
	return { scope: { workspaceId: scope.workspaceId, environmentId, resourceIds: scope.resourceIds }, params };
}
