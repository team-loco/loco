import { Navigate } from "react-router";
import { PageLoading } from "@/components/design/Page";
import { useMyScopes } from "@/hooks/useMyScopes";
import { SYSTEM_PATH, systemAccess } from "@/lib/system";
import { WebhooksPage } from "../webhooks/WebhooksPage";

export function SystemWebhooks() {
	const scopes = useMyScopes();
	if (scopes.isLoading) return <PageLoading />;
	if (systemAccess(scopes.scopes) !== "admin") return <Navigate to={SYSTEM_PATH} replace />;
	return <WebhooksPage orgId="" workspaceId="" workspaceName="this installation" />;
}
