import { Navigate, useParams } from "react-router";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { Page } from "@/components/design/Page";
import { ErrorState } from "@/components/design/ErrorState";
import { useWorkspaceGate } from "@/hooks/useWorkspaceGate";
import { PreviewsPage } from "./previews/PreviewsPage";

export function Previews() {
	const { orgId = "", workspaceId = "" } = useParams();
	const { phase, scopes, query, error, workspaceName } = useWorkspaceGate(orgId, workspaceId, Scope.READ);
	if (phase === "denied") return <Navigate to=".." relative="path" replace />;
	if (phase === "failed")
		return (
			<Page>
				<ErrorState error={error} what="previews" rpc={getWorkspace} scope="role" onRetry={query.refetch} />
			</Page>
		);
	return (
		<PreviewsPage
			key={workspaceId}
			orgId={orgId}
			workspaceId={workspaceId}
			workspaceName={workspaceName}
			canWrite={scopes.holds(orgId, workspaceId, Scope.WRITE)}
			canAdmin={scopes.holds(orgId, workspaceId, Scope.ADMIN)}
			gating={phase === "waiting"}
		/>
	);
}
