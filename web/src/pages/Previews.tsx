import { Navigate, useParams } from "react-router";
import { useQuery } from "@connectrpc/connect-query";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { Page } from "@/components/design/Page";
import { ErrorState } from "@/components/design/ErrorState";
import { Skeleton } from "@/components/design/Skeleton";
import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { PreviewsPage } from "./previews/PreviewsPage";

export function Previews() {
	const { orgId = "", workspaceId = "" } = useParams();
	const scopes = useMyScopes();
	const reader = scopes.holds(orgId, workspaceId, Scope.READ);
	const query = useQuery(getWorkspace, { workspaceId }, { enabled: reader });
	const error = useHeldError(query.error, retrying(query));
	const workspaceLoading = reader && query.isPending && error === null;
	if (scopes.isLoading || workspaceLoading)
		return (
			<Page>
				<Skeleton className="h-40" />
			</Page>
		);
	if (!reader) return <Navigate to=".." relative="path" replace />;
	if (query.data?.workspace === undefined)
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
			workspaceName={query.data.workspace.name}
			canWrite={scopes.holds(orgId, workspaceId, Scope.WRITE)}
			canAdmin={scopes.holds(orgId, workspaceId, Scope.ADMIN)}
		/>
	);
}
