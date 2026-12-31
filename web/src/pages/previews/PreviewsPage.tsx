import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import {
	deleteEnvironment,
	listEnvironments,
} from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import type { Preview } from "@gen/loco/preview/v1/preview_pb";
import { extendPreview, listPreviews } from "@gen/loco/preview/v1/preview-PreviewService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { ClockIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router";

import { useHeldRead } from "@/hooks/useHeldError";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { DocsButton } from "@/components/design/DocsButton";
import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { EmptyHero } from "@/components/design/EmptyHero";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { pageView } from "@/lib/page-gate";
import { ListLoading, Page, PageHeader, Section } from "@/components/design/Page";
import { RowMenu } from "@/components/design/RowMenu";
import { useNow } from "@/hooks/useNow";
import { toastConnectError } from "@/lib/error-handler";
import { EXTEND_HOURS, extendHours, previewSource } from "@/lib/previews";
import { resourcesPath } from "@/lib/routes";
import { formatRelative, tsMs } from "@/lib/time";
import { toast } from "@/lib/toast";

import { DOCS_URL } from "../splash/links";

const PREVIEW_DOCS = `${DOCS_URL}/deployment/previews/`;
const CLOCK_TICK_MS = 60_000;

export function PreviewsPage({
	orgId,
	workspaceId,
	workspaceName,
	canWrite,
	canAdmin,
	gating = false,
}: {
	orgId: string;
	workspaceId: string;
	workspaceName?: string | undefined;
	canWrite: boolean;
	canAdmin: boolean;
	/** The caller's access or the workspace is still being read, so nothing can be listed yet. */
	gating?: boolean;
}) {
	const queryClient = useQueryClient();
	const query = useQuery(listPreviews, { workspaceId }, { enabled: !gating });
	const error = useHeldRead(query);
	const extend = useMutation(extendPreview);
	const remove = useMutation(deleteEnvironment);
	const [deleting, setDeleting] = useState<Preview | null>(null);
	const now = useNow(CLOCK_TICK_MS).getTime();
	const refresh = () => {
		const input = { workspaceId };
		void queryClient.invalidateQueries({
			queryKey: createConnectQueryKey({ schema: listPreviews, input, cardinality: "finite" }),
		});
		void queryClient.invalidateQueries({
			queryKey: createConnectQueryKey({ schema: listEnvironments, input, cardinality: "finite" }),
		});
	};

	const onExtend = (preview: Preview) => {
		extend.mutate(
			{ environmentId: preview.environmentId, hours: extendHours(tsMs(preview.expiresAt), Date.now()) },
			{
				onSuccess: () => {
					toast.success(withCode`Extended ${preview.slug}`);
					refresh();
				},
				onError: (err) => {
					toastConnectError(err, "Could not extend the preview");
				},
			},
		);
	};
	const confirmDelete = (preview: Preview) => {
		remove.mutate(
			{ environmentId: preview.environmentId },
			{
				onSuccess: () => {
					toast.success(withCode`Deleted ${preview.slug}`);
					setDeleting(null);
					refresh();
				},
				onError: (err) => {
					toastConnectError(err, "Could not delete the preview");
				},
			},
		);
	};

	const previews = query.data?.previews ?? [];
	const table = useDataTable("previews", {
		data: previews,
		getRowId: (p) => p.environmentId,
		columns: previewColumns({
			orgId,
			workspaceId,
			workspaceName: workspaceName ?? "",
			now,
			canWrite,
			canAdmin,
			onExtend,
			onDelete: setDeleting,
		}),
	});

	const listPending = query.isPending && error === null;
	const view = pageView({
		pending: listPending,
		failed: query.data === undefined,
		empty: previews.length === 0,
		unmatched: false,
	});

	return (
		<Page className="gap-[22px]">
			<PageHeader title="Previews" actions={previews.length > 0 ? <DocsButton href={PREVIEW_DOCS} /> : undefined} />
			{view === "empty" ? (
				<EmptyHero
					title="No previews"
					subtitle={
						<>
							A pull request, or <InlineCode>loco preview deploy</InlineCode>, copies a base environment into a preview
							that Loco deletes when it expires or the pull request closes.
						</>
					}
				>
					<div className="mt-1.5 flex justify-center">
						<DocsButton href={PREVIEW_DOCS} />
					</div>
				</EmptyHero>
			) : (
				<Section loading={view === "loading"}>
					{view === "loading" && <ListLoading />}
					{view === "failed" && <ErrorState error={error} what="previews" rpc={listPreviews} onRetry={query.refetch} />}
					{view === "list" && <DataTable table={table} label="Previews" />}
				</Section>
			)}

			<ConfirmDialog
				open={deleting !== null}
				title="Delete preview?"
				description="The preview's deployments, domains, secrets and bucket objects are deleted. It cannot be undone."
				confirmLabel="Delete preview"
				pendingLabel="Deleting…"
				pending={remove.isPending}
				onConfirm={() => {
					if (deleting !== null) confirmDelete(deleting);
				}}
				onClose={() => {
					setDeleting(null);
				}}
			/>
		</Page>
	);
}

function previewColumns({
	orgId,
	workspaceId,
	workspaceName,
	now,
	canWrite,
	canAdmin,
	onExtend,
	onDelete,
}: {
	orgId: string;
	workspaceId: string;
	workspaceName: string;
	now: number;
	canWrite: boolean;
	canAdmin: boolean;
	onExtend: (preview: Preview) => void;
	onDelete: (preview: Preview) => void;
}): DataColumn<Preview>[] {
	return [
		{
			id: "preview",
			header: "Preview",
			size: 160,
			minSize: 120,
			meta: { primary: true, grow: true },
			cell: ({ row: { original: preview } }) => (
				<Link
					to={`${resourcesPath(orgId, workspaceId)}?env=${encodeURIComponent(preview.slug)}`}
					className="block truncate font-mono text-[13px] hover:underline"
				>
					{preview.slug}
				</Link>
			),
		},
		{
			id: "source",
			header: "Source",
			size: 200,
			minSize: 120,
			meta: { hideOnMobile: true, cellClassName: "font-mono text-[12.5px] text-fg2" },
			cell: ({ row: { original: preview } }) => <CellText text={previewSource(preview)} />,
		},
		{
			id: "base",
			header: "Copies",
			size: 120,
			minSize: 90,
			meta: { hideOnMobile: true, fit: true, cellClassName: "font-mono text-[12.5px] text-fg2" },
			cell: ({ row: { original: preview } }) => <CellText text={preview.baseSlug} />,
		},
		{
			id: "expires",
			header: "Expires",
			size: 110,
			minSize: 90,
			meta: { fit: true, cellClassName: "text-[12.5px] whitespace-nowrap text-fg3" },
			cell: ({ row: { original: preview } }) => formatRelative(tsMs(preview.expiresAt), now),
		},
		{
			id: "menu",
			meta: { pinEnd: true, label: "Actions" },
			cell: ({ row: { original: preview } }) => (
				<RowMenu label={`Actions for ${preview.slug}`} title={preview.slug} monoTitle>
					<DropdownMenuItem
						disabled={!canWrite}
						title={canWrite ? undefined : `Requires Write on ${workspaceName}`}
						onClick={() => {
							onExtend(preview);
						}}
					>
						<ClockIcon />
						Extend by {EXTEND_HOURS.toString()} hours
					</DropdownMenuItem>
					<DropdownMenuItem
						variant="destructive"
						disabled={!canAdmin}
						title={canAdmin ? undefined : `Requires Admin on ${workspaceName}`}
						onClick={() => {
							onDelete(preview);
						}}
					>
						<Trash2Icon />
						Delete preview
					</DropdownMenuItem>
				</RowMenu>
			),
		},
	];
}
