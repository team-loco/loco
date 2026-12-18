import { useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import {
	ArchiveIcon,
	ArrowLeftIcon,
	EllipsisIcon,
	KeyRoundIcon,
	PlugIcon,
	Settings2Icon,
	Trash2Icon,
} from "lucide-react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useState } from "react";
import { useNavigate } from "react-router";
import { deleteResource, listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceStatus, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import { DeleteResourceDialog } from "@/components/DeleteResourceDialog";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { EmptyState } from "@/components/design/EmptyState";
import { withCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Page } from "@/components/design/Page";
import { ResourceStatusBadge } from "@/components/design/StatusBadge";
import { ToggleChip } from "@/components/design/ToggleChip";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { useOrgLimitDetails } from "@/hooks/useOrgLimits";
import { useWidth } from "@/hooks/useWidth";
import { workspaceResourcesKey } from "@/hooks/workspace-resources";
import { bucketAddress, configuredBucket, s3Endpoint } from "@/lib/bucket";
import { describeRules } from "@/lib/bucket-expiry";
import { toastConnectError } from "@/lib/error-handler";
import { environmentDomain, environmentStatus } from "@/lib/resource-status";
import { resourcesPath, withEnv } from "@/lib/routes";
import { maybeTsMs } from "@/lib/time";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { ResourceAddress } from "@/pages/resource/ResourceAddress";
import { Switcher } from "@/pages/resource/ResourceHeader";

import { BucketSettingsView } from "./BucketSettings";
import { bucketNotice, dayLabel } from "./bucket-page";
import { BucketCopyItems } from "./BucketCopyItems";
import { Connection } from "./Connection";
import { FactsStrip } from "./FactsStrip";
import { ObjectsSection } from "./ObjectsSection";
import { RotateKeysDialog } from "./RotateKeysDialog";
import { UsageSection } from "./UsageSection";

const CLOCK_TICK_MS = 60_000;

type Modal = "rotate" | "delete";

/** The page of a bucket: its objects, usage and connection variables in one environment. */
export function BucketPage({
	resource,
	environmentId,
	refresh,
}: {
	resource: Resource;
	environmentId: string | undefined;
	refresh: () => Promise<void>;
}) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const navigate = useNavigate();
	const transport = useTransport();
	const queryClient = useQueryClient();
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const pref = useTimePreferences();
	const [titleWidth, measureTitle] = useWidth();
	const { holds } = useMyScopes();
	const [{ env, tab }, setParams] = useQueryStates({
		env: parseAsString,
		tab: parseAsStringLiteral(["overview", "settings"] as const).withDefault("overview"),
	});
	const [modal, setModal] = useState<Modal | null>(null);
	const [settingsOpened, setSettingsOpened] = useState(tab === "settings");
	if (tab === "settings" && !settingsOpened) setSettingsOpened(true);
	const envId = environmentId ?? "";
	const { environments } = useEnvironments();
	const envName = environments.find((e) => e.id === environmentId)?.name;
	const del = useMutation(deleteResource, {
		onSuccess: async () => {
			await queryClient.invalidateQueries({ queryKey: workspaceResourcesKey(transport, resource.workspaceId) });
		},
	});
	const outputsQuery = useQuery(
		listResourceOutputs,
		{ environmentId: envId, resourceId: resource.id },
		{ enabled: environmentId !== undefined },
	);
	const mine = outputsQuery.data?.resources[0];

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const canWrite = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.WRITE, resource.id);
	const canDelete = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.ADMIN, resource.id);
	const status = environmentStatus(resource, environmentId);
	const notice = bucketNotice(status);
	const uploadsPaused = useOrgLimitDetails(activeOrgId ?? "")?.bucketWritesPaused === true;
	const bucket = configuredBucket(resource, envId);
	const domain = environmentDomain(resource, environmentId);
	const address = bucketAddress(domain);
	const endpoint = s3Endpoint(mine?.outputs ?? [], domain);

	// The server decides whether the replaced keys still work, so the dialog reads a fresh answer.
	const openRotate = () => {
		void outputsQuery.refetch();
		setModal("rotate");
	};

	const handleDelete = async () => {
		try {
			await del.mutateAsync({ resourceId: resource.id });
			toast.success(withCode`Deleted ${resource.name}`);
			setModal(null);
			if (hasWs) void navigate(withEnv(resourcesPath(activeOrgId, activeWorkspaceId), env));
		} catch (err) {
			toastConnectError(err, "Failed to delete resource");
		}
	};
	const showConnection = () => {
		void setParams({ tab: null }, { history: "push" }).then(() => {
			requestAnimationFrame(() => document.getElementById("connection")?.scrollIntoView());
		});
	};

	return (
		<Page className="gap-5">
			<div className="flex flex-wrap items-start justify-between gap-4">
				<div className="flex min-w-0 grow basis-64 flex-col gap-2">
					<div className="flex flex-wrap items-center gap-3">
						<div className="flex items-center gap-1">
							<h1
								ref={measureTitle}
								className="m-0 text-[28px] leading-[1.15] font-normal tracking-[-0.03em] break-all"
							>
								{resource.name}
							</h1>
							<Switcher current={resource} environmentId={envId} offset={titleWidth + 4} />
						</div>
						<span
							data-slot="bucket-type"
							className="inline-flex h-6 items-center gap-[5px] rounded-[5px] px-2 text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line2)] [&_svg]:size-3.5 [&_svg]:text-fg3"
						>
							<ArchiveIcon />
							Bucket
						</span>
						{bucket !== undefined && status?.status !== ResourceStatus.HEALTHY && (
							<ResourceStatusBadge status={status?.status} />
						)}
					</div>
					{address !== null && <ResourceAddress url={address} copyName="Copy bucket address" />}
					{(resource.description ?? "") !== "" && <p className="m-0 text-[13.5px] text-fg2">{resource.description}</p>}
				</div>
				<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
					<Button variant="ghost" size="sm" onClick={showConnection}>
						<PlugIcon />
						Connection details
					</Button>
					<ToggleChip
						variant="button"
						className="h-7.5 px-2.5 text-[12.5px]"
						pressed={tab === "settings"}
						onPressedChange={(pressed) => {
							void setParams({ tab: pressed ? "settings" : null }, { history: "push" });
						}}
					>
						<Settings2Icon />
						Resource settings
					</ToggleChip>
					<DropdownMenu>
						<DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
							<EllipsisIcon />
						</DropdownMenuTrigger>
						<DropdownMenuContent align="end" className="w-auto min-w-[200px] rounded-lg p-1">
							<BucketCopyItems address={address} endpoint={endpoint} />
							<DropdownMenuItem
								disabled={!canWrite || bucket === undefined}
								title={canWrite ? undefined : NEEDS_WRITE}
								onClick={openRotate}
							>
								<KeyRoundIcon className="text-fg3" />
								Rotate keys
							</DropdownMenuItem>
							<DropdownMenuSeparator />
							<DropdownMenuItem
								variant="destructive"
								disabled={!canDelete}
								title={canDelete ? undefined : NEEDS_ADMIN}
								onClick={() => {
									setModal("delete");
								}}
							>
								<Trash2Icon />
								Delete resource
							</DropdownMenuItem>
						</DropdownMenuContent>
					</DropdownMenu>
				</div>
			</div>

			{tab === "settings" && (
				<div className="flex items-center gap-3 border-b border-line pb-3.5">
					<Button
						variant="outline"
						size="sm"
						onClick={() => {
							void setParams({ tab: null }, { history: "push" });
						}}
					>
						<ArrowLeftIcon />
						Overview
					</Button>
					<span className="text-[13px] text-fg3">
						Settings for {resource.name}
						{envName === undefined ? "" : ` in ${envName}`}
					</span>
				</div>
			)}
			{tab === "settings" && environmentId === undefined && (
				<EmptyState title="No environment">Choose an environment to edit this bucket's settings.</EmptyState>
			)}
			{environmentId !== undefined && bucket === undefined && (
				<EmptyState title="Not in this environment">
					{`${envName ?? "This environment"} has no copy of this bucket. Switch environment to see it.`}
				</EmptyState>
			)}
			{environmentId !== undefined && bucket !== undefined && settingsOpened && (
				<div hidden={tab !== "settings"}>
					<BucketSettingsView
						resource={resource}
						environmentId={environmentId}
						keysCreatedAtMs={maybeTsMs(mine?.keysCreatedAt)}
						nowMs={nowMs}
						canWrite={canWrite}
						canDelete={canDelete}
						onRotate={openRotate}
						onDelete={() => {
							setModal("delete");
						}}
						onSaved={refresh}
					/>
				</div>
			)}
			{tab !== "settings" && environmentId === undefined && (
				<EmptyState title="No environment">Choose an environment to see this bucket.</EmptyState>
			)}
			{tab !== "settings" && environmentId !== undefined && bucket !== undefined && (
				<>
					{uploadsPaused && (
						<Notice tone="warn" title="Uploads are paused">
							Your organization reached its bucket storage limit, so every bucket in it refuses uploads. Reads, lists
							and deletes still work. Delete objects, or ask for a higher limit.
						</Notice>
					)}
					{notice !== null && (
						<Notice tone="bad" detail={notice.detail === "" ? undefined : notice.detail}>
							{notice.message}
						</Notice>
					)}
					<FactsStrip
						region={bucket.region}
						expire={describeRules(bucket.expiryRules)}
						created={dayLabel(maybeTsMs(resource.createdAt), nowMs, pref)}
					/>
					<ObjectsSection resource={resource} environmentId={environmentId} canWrite={canWrite} />
					<UsageSection resource={resource} environmentId={environmentId} />
					<Connection resource={resource} environmentId={environmentId} canWrite={canWrite} query={outputsQuery} />
				</>
			)}
			{environmentId !== undefined && (
				<RotateKeysDialog
					resource={resource}
					environmentId={environmentId}
					previousKeysExpireAtMs={maybeTsMs(mine?.previousKeysExpireAt)}
					keysCheck={outputsQuery.isFetching ? "checking" : outputsQuery.isError ? "failed" : "done"}
					open={modal === "rotate"}
					onClose={() => {
						setModal(null);
					}}
				/>
			)}
			<DeleteResourceDialog
				open={modal === "delete"}
				onOpenChange={(open) => {
					if (!open) setModal(null);
				}}
				resource={resource}
				confirmLabel={`Delete ${resource.name}`}
				pending={del.isPending}
				onConfirm={() => {
					void handleDelete();
				}}
			/>
		</Page>
	);
}
