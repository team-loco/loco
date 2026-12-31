import { Scope } from "@gen/loco/token/v1/token_pb";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { withEnv, workspacePath } from "@/lib/routes";

/** Empty state for a telemetry view in a workspace with no deployed resource. */
export function NoTelemetry({ what }: { what: "Logs" | "Metrics" | "Traces" }) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active } = useEnvironments();
	const orgId = activeOrgId ?? "";
	const workspaceId = activeWorkspaceId ?? "";
	const canWrite = useMyScopes().holds(orgId, workspaceId, Scope.WRITE);
	const dashboard = withEnv(workspacePath(orgId, workspaceId), active?.slug ?? null);
	return (
		<EmptyHero
			title={`No ${what.toLowerCase()} yet`}
			subtitle={`${what} show up here once a service or job is running.`}
		>
			{canWrite && (
				<Button size="lg" className="mt-2" nativeButton={false} render={<Link to={dashboard} />}>
					Create a resource
				</Button>
			)}
		</EmptyHero>
	);
}
