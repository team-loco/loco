import { Navigate, useParams } from "react-router";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { ErrorState } from "@/components/design/ErrorState";
import { Page } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";

import { SecretsPage } from "./secrets/SecretsPage";

export function Secrets() {
	const { orgId = "", workspaceId = "" } = useParams();
	const scopes = useMyScopes();
	const { active, isLoading, error, refetch } = useEnvironments();
	const canRead = scopes.holds(orgId, workspaceId, Scope.READ);
	if (scopes.isLoading || isLoading)
		return (
			<Page>
				<Skeleton className="h-40" />
			</Page>
		);
	// A list that failed to load says nothing about whether the workspace has an environment.
	if (canRead && error !== null)
		return (
			<Page>
				<ErrorState error={error} what="environments" rpc={listEnvironments} onRetry={async () => await refetch()} />
			</Page>
		);
	if (!canRead || active === undefined) return <Navigate to=".." relative="path" replace />;
	return (
		<SecretsPage
			key={active.id}
			orgId={orgId}
			workspaceId={workspaceId}
			environmentId={active.id}
			environmentName={active.name}
			environmentSlug={active.slug}
			canWrite={scopes.holds(orgId, workspaceId, Scope.WRITE)}
		/>
	);
}
