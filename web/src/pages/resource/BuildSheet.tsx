import { skipToken, useQuery } from "@connectrpc/connect-query";
import { getBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import type { Build } from "@gen/loco/build/v1/build_pb";

import { PartialError } from "@/components/design/ErrorState";
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { Skeleton } from "@/components/design/Skeleton";
import { StatusBadge } from "@/components/design/StatusBadge";
import { useHeldRead } from "@/hooks/useHeldError";
import { formatShortId } from "@/lib/utils";

import { buildPollInterval, buildStatusStyle } from "./builds";
import { BuildButtons, BuildFacts, BuildLogSection, BuildMessage } from "./BuildsTable";

/** One build: its status, why it stopped, its facts and its log. */
export function BuildSheet({
	buildId,
	workspaceId,
	canWrite,
	deploymentsFor,
	logsHref,
	onCanceled,
	onClose,
}: {
	/** The open build; null keeps the sheet closed. */
	buildId: string | null;
	workspaceId: string;
	canWrite: boolean;
	/** Opens the deployments of a build; undefined when none runs it. */
	deploymentsFor: (buildId: string) => (() => void) | undefined;
	logsHref: (buildId: string, build?: Build) => string | undefined;
	onCanceled: () => void;
	onClose: () => void;
}) {
	const query = useQuery(getBuild, buildId === null ? skipToken : { buildId }, {
		refetchInterval: (q) => buildPollInterval(q.state.data?.build),
	});
	const error = useHeldRead(query);
	const build = query.data?.build;
	const loading = buildId !== null && query.isPending && error === null;
	return (
		<Sheet
			open={buildId !== null}
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<SheetContent size="wide" resizeKey="build">
				<SheetHeader className="flex-wrap gap-2">
					<SheetTitle>Build {buildId === null ? "" : formatShortId(buildId)}</SheetTitle>
					{build !== undefined && <StatusBadge {...buildStatusStyle(build.status, build.sourceType)} />}
				</SheetHeader>
				<SheetBody>
					{loading && (
						<div role="status" aria-label="Loading build" className="flex flex-col gap-[18px]">
							<Skeleton className="h-6 w-full" />
							<Skeleton className="h-40 w-full" />
						</div>
					)}
					{error !== null && <PartialError title="Couldn’t load the build" error={error} onRetry={query.refetch} />}
					{build !== undefined && (
						<>
							<BuildMessage build={build} />
							<BuildFacts build={build} />
							<BuildButtons
								build={build}
								onShowDeployments={deploymentsFor(build.id)}
								canWrite={canWrite}
								onCanceled={() => {
									onCanceled();
									void query.refetch();
								}}
							/>
							<BuildLogSection
								build={build}
								workspaceId={workspaceId}
								logsHref={logsHref(build.id, build)}
								className="min-h-[280px] flex-1"
								logClassName="max-h-none"
							/>
						</>
					)}
				</SheetBody>
			</SheetContent>
		</Sheet>
	);
}
