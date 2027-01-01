import { useQuery } from "@connectrpc/connect-query";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";

import { PageTitle } from "@/components/PageTitle";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { ErrorState } from "@/components/design/ErrorState";
import { withCode } from "@/components/design/InlineCode";
import { Page, PageLoading } from "@/components/design/Page";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { standardEnvironments } from "@/lib/previews";

/** What a workspace page shows when its address names an environment the loaded list does not have. */
export function EnvironmentNotFound({ name, onOpen }: { name: string; onOpen: (environment: Environment) => void }) {
	const { activeWorkspaceId } = useOrgWorkspace();
	// The loaded list can be older than the environment, so it is read again before the name counts as missing.
	const list = useQuery(listEnvironments, { workspaceId: activeWorkspaceId ?? "" }, { refetchOnMount: "always" });
	const error = useHeldRead(list);
	if (error !== null)
		return (
			<Page>
				<ErrorState error={error} what="environments" rpc={listEnvironments} onRetry={list.refetch} />
			</Page>
		);
	if (!list.isFetchedAfterMount) return <PageLoading />;
	return (
		<Page>
			<PageTitle title="Environment not found" />
			<EmptyHero title="Environment not found" subtitle={withCode`This workspace has no environment named ${name}.`}>
				<div className="mt-1.5 flex flex-wrap justify-center gap-2">
					{standardEnvironments(list.data?.environments ?? []).map((environment) => (
						<Button
							key={environment.id}
							variant="outline"
							onClick={() => {
								onOpen(environment);
							}}
						>
							{environment.name}
						</Button>
					))}
				</div>
			</EmptyHero>
		</Page>
	);
}
