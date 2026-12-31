import { Link } from "react-router";

import { EmptyState } from "@/components/design/EmptyState";
import { NavArrow } from "@/components/design/NavArrow";
import { Section } from "@/components/design/Page";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { settingsPath } from "@/lib/routes";

/** The body of a page that needs an environment, in a workspace without one. */
export function NoEnvironments() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	return (
		<Section>
			<EmptyState title="No environments yet">
				Create one in{" "}
				<Link
					to={settingsPath(activeOrgId ?? "", activeWorkspaceId ?? "", "workspace")}
					className="group/nav text-foreground"
				>
					workspace settings
					<NavArrow className="ml-1 inline-block" />
				</Link>{" "}
				to start deploying.
			</EmptyState>
		</Section>
	);
}
