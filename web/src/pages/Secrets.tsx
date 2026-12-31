import { Navigate, useParams } from "react-router";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { ErrorState } from "@/components/design/ErrorState";
import { Page } from "@/components/design/Page";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { gatePhase } from "@/lib/page-gate";

import { SecretsPage } from "./secrets/SecretsPage";

export function Secrets() {
	const { orgId = "", workspaceId = "" } = useParams();
	const scopes = useMyScopes();
	const { active, isLoading, error, refetch } = useEnvironments();
	const canRead = scopes.holds(orgId, workspaceId, Scope.READ);
	const phase = gatePhase({
		waiting: scopes.isLoading || isLoading,
		permitted: canRead,
		loaded: error === null,
	});
	// A list that failed to load says nothing about whether the workspace has an environment.
	if (phase === "failed")
		return (
			<Page>
				<ErrorState error={error} what="environments" rpc={listEnvironments} onRetry={async () => await refetch()} />
			</Page>
		);
	if (phase === "denied" || (phase === "ready" && active === undefined))
		return <Navigate to=".." relative="path" replace />;
	return (
		<SecretsPage
			orgId={orgId}
			workspaceId={workspaceId}
			environment={active}
			canWrite={scopes.holds(orgId, workspaceId, Scope.WRITE)}
		/>
	);
}
