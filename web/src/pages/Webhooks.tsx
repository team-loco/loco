import { Navigate, useParams } from "react-router";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { Page } from "@/components/design/Page";
import { ErrorState } from "@/components/design/ErrorState";
import { useWorkspaceGate } from "@/hooks/useWorkspaceGate";
import { WebhooksPage } from "./webhooks/WebhooksPage";

export function Webhooks() {
	const { orgId = "", workspaceId = "" } = useParams();
	const { phase, query, error, workspaceName } = useWorkspaceGate(orgId, workspaceId, Scope.ADMIN);
	if (phase === "denied") return <Navigate to=".." relative="path" replace />;
	if (phase === "failed")
		return (
			<Page>
				<ErrorState error={error} what="webhooks" rpc={getWorkspace} scope="role" onRetry={query.refetch} />
			</Page>
		);
	return (
		<WebhooksPage
			key={workspaceId}
			orgId={orgId}
			workspaceId={workspaceId}
			workspaceName={workspaceName}
			gating={phase === "waiting"}
		/>
	);
}
