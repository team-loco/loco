import { useHeldRead } from "@/hooks/useHeldError";
import { useSearchShortcut } from "@/hooks/useSearchShortcut";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import type { Webhook } from "@gen/loco/webhook/v1/webhook_pb";
import {
	deleteWebhook,
	listWebhookDeliveries,
	listWebhooks,
} from "@gen/loco/webhook/v1/webhook-WebhookService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { PlusIcon } from "lucide-react";
import { useState } from "react";
import { toast } from "@/lib/toast";

import { Unavailable } from "@/components/design/Unavailable";
import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { ErrorState } from "@/components/design/ErrorState";
import { ListLoading, Page, PageHeader, Section } from "@/components/design/Page";
import { SearchInput } from "@/components/design/SearchInput";
import { parseAsString, useQueryStates } from "nuqs";
import { WebhookActions } from "./WebhookActions";
import { Skeleton } from "@/components/design/Skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { toastConnectError } from "@/lib/error-handler";
import { useTokenPage } from "@/hooks/useTokenPage";
import { formatTotal } from "@/lib/paging";
import { cn } from "@/lib/utils";
import { LimitCount, LimitedAction } from "@/components/design/LimitedAction";
import { DocsButton } from "@/components/design/DocsButton";
import { EmptyHero } from "@/components/design/EmptyHero";
import { useOrgLimitsRead } from "@/hooks/useOrgLimits";
import { pageView } from "@/lib/page-gate";
import { limitReason, limitUsage } from "@/lib/limits";

import { NewWebhookDialog } from "./NewWebhookDialog";
import { WebhookDrawer } from "./WebhookDrawer";
import { DOCS_URL } from "../splash/links";
import { DELIVERY_TICKS, type Tick, eventsSummary, hasPending, refreshDeliveries, tickStrip } from "./webhooks";
import { InlineCode } from "@/components/design/InlineCode";
import { formatDate, maybeTsMs } from "@/lib/time";

const PENDING_REFRESH_MS = 5_000;
const WEBHOOK_DOCS = `${DOCS_URL}/operations/webhooks/`;

const TICK_CLASS: Record<Tick, string> = {
	ok: "bg-ok-glyph opacity-75",
	warn: "bg-warn",
	err: "bg-err",
	off: "bg-fg4",
};

export function WebhooksPage({
	orgId,
	workspaceId,
	workspaceName,
	gating = false,
}: {
	orgId: string;
	workspaceId: string;
	workspaceName?: string | undefined;
	/** The caller's access or the workspace is still being read, so nothing can be listed or created yet. */
	gating?: boolean;
}) {
	const searchRef = useSearchShortcut();
	const queryClient = useQueryClient();
	const query = useQuery(
		listWebhooks,
		{
			workspaceId,
			installation: workspaceId === "",
		},
		{ enabled: !gating },
	);
	const error = useHeldRead(query);
	const limitsRead = useOrgLimitsRead(orgId);
	const limits = limitsRead.limits?.limits;
	const remove = useMutation(deleteWebhook);
	const [{ new: creating, types, hook: openId }, setParams] = useQueryStates({
		new: parseAsString,
		types: parseAsString,
		hook: parseAsString,
	});
	const [search, setSearch] = useState("");
	const setCreating = (open: boolean) => {
		void setParams({ new: open ? "1" : null, types: open ? types : null }, { history: "replace" });
	};
	const setOpenId = (id: string | null) => {
		void setParams({ hook: id }, { history: "replace" });
	};
	const [deleting, setDeleting] = useState<Webhook | null>(null);

	const webhooks = query.data?.webhooks ?? [];
	const filtered = webhooks.filter((w) =>
		`${w.name} ${w.url} ${w.eventTypes.join(" ")}`.toLowerCase().includes(search.toLowerCase()),
	);
	const opened = webhooks.find((w) => w.id === openId) ?? null;
	const listKey = createConnectQueryKey({
		schema: listWebhooks,
		input: { workspaceId, installation: workspaceId === "" },
		cardinality: "finite",
	});

	const confirmDelete = (webhook: Webhook) => {
		remove.mutate(
			{ workspaceId, installation: workspaceId === "", webhookId: webhook.id },
			{
				onSuccess: () => {
					toast.success("Deleted webhook");
					setDeleting(null);
					if (openId === webhook.id) setOpenId(null);
					void queryClient.invalidateQueries({ queryKey: listKey });
				},
				onError: (err) => {
					toastConnectError(err, "Could not delete the webhook");
				},
			},
		);
	};

	const onChanged = () => {
		void queryClient.invalidateQueries({ queryKey: listKey });
		void refreshDeliveries(queryClient);
	};
	const table = useDataTable("webhooks", {
		columns: webhookColumns({
			workspaceId,
			workspaceName: workspaceName ?? "",
			onOpen: setOpenId,
			onDelete: setDeleting,
			onChanged,
		}),
		data: filtered,
		getRowId: (w) => w.id,
	});

	const usage =
		query.data === undefined || workspaceId === ""
			? null
			: limitUsage(webhooks.length, limits?.webhooksPerWorkspace, "webhooks", "workspace");
	const createBlocked = limitReason(usage);
	// Creating waits for the list and the limit, so a click never opens the dialog at a limit.
	const listPending = query.isPending && error === null;
	const createUnknown = listPending || limitsRead.loading;
	const newWebhook = (
		<LimitedAction reason={createBlocked}>
			<Button
				variant="default"
				className={createBlocked === null && createUnknown ? "disabled:cursor-pointer disabled:opacity-100" : undefined}
				disabled={createBlocked !== null || createUnknown}
				onClick={() => {
					setCreating(true);
				}}
			>
				<PlusIcon />
				New webhook
			</Button>
		</LimitedAction>
	);

	const noWebhooks = query.data !== undefined && webhooks.length === 0;
	const view = pageView({
		pending: listPending,
		failed: error !== null,
		empty: noWebhooks,
		unmatched: filtered.length === 0,
	});

	return (
		<Page className="gap-[22px]">
			<PageHeader
				title={
					<>
						Webhooks
						<LimitCount usage={usage} />
					</>
				}
				actions={newWebhook}
			/>
			{view === "empty" ? (
				<EmptyHero
					title="No webhooks yet"
					subtitle={
						<>
							Loco sends a signed <InlineCode>POST</InlineCode> to your URL when something happens in{" "}
							{workspaceId === "" ? "this installation" : <InlineCode>{workspaceName}</InlineCode>}.
						</>
					}
				>
					<div className="mt-1.5 flex flex-wrap justify-center gap-2">
						{newWebhook}
						<DocsButton href={WEBHOOK_DOCS} />
					</div>
				</EmptyHero>
			) : (
				<Section
					loading={view === "loading"}
					search={
						<SearchInput
							ref={searchRef}
							aria-keyshortcuts="/"
							aria-label="Search webhooks"
							placeholder="Search by name, URL or event type"
							value={search}
							onClear={() => {
								setSearch("");
							}}
							onChange={(e) => {
								setSearch(e.target.value);
							}}
						/>
					}
				>
					{view === "loading" && <ListLoading />}
					{view === "failed" && <ErrorState error={error} what="webhooks" rpc={listWebhooks} onRetry={query.refetch} />}
					{view === "unmatched" && <div className="px-5 py-7 text-center text-[13px] text-fg3">No webhooks match.</div>}
					{view === "list" && (
						<DataTable
							table={table}
							label="Webhooks"
							activeRowId={openId}
							onRowClick={(row) => {
								setOpenId(row.id);
							}}
						/>
					)}
				</Section>
			)}

			<WebhookDrawer
				workspaceId={workspaceId}
				workspaceName={workspaceName ?? ""}
				webhook={opened}
				onDelete={() => {
					setDeleting(opened);
				}}
				onClose={() => {
					setOpenId(null);
				}}
			/>

			<NewWebhookDialog
				workspaceId={workspaceId}
				workspaceName={workspaceName ?? ""}
				initialTypes={types?.split(",").filter(Boolean) ?? []}
				open={creating === "1"}
				onClose={() => {
					setCreating(false);
				}}
				onCreated={() => {
					void queryClient.invalidateQueries({ queryKey: listKey });
				}}
			/>

			<ConfirmDialog
				open={deleting !== null}
				title="Delete webhook?"
				description={
					<>
						Deliveries to <InlineCode>{deleting?.url}</InlineCode> stop right away.
					</>
				}
				confirmLabel="Delete webhook"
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

function Created({ webhook }: { webhook: Webhook }) {
	const timePref = useTimePreferences();
	return <>{formatDate(maybeTsMs(webhook.createdAt), timePref)}</>;
}

function webhookColumns({
	workspaceId,
	workspaceName,
	onOpen,
	onDelete,
	onChanged,
}: {
	workspaceId: string;
	workspaceName: string;
	onOpen: (id: string) => void;
	onDelete: (webhook: Webhook) => void;
	onChanged: () => void;
}): DataColumn<Webhook>[] {
	return [
		{
			id: "endpoint",
			header: "Endpoint",
			size: 160,
			minSize: 140,
			meta: { primary: true, grow: true },
			cell: ({ row: { original: webhook } }) => {
				const url = new URL(webhook.url);
				return (
					<Tooltip>
						<TooltipTrigger
							render={
								<button
									type="button"
									aria-label={`Deliveries for ${webhook.url}`}
									className="block w-full min-w-0 text-left font-mono"
									onClick={() => {
										onOpen(webhook.id);
									}}
								/>
							}
						>
							<span className={cn("block truncate text-[13px]", webhook.name !== "" && "font-sans")}>
								{webhook.name === "" ? url.host : webhook.name}
							</span>
							<span className="block truncate text-[11.5px] text-fg3">
								{`${webhook.name === "" ? "" : url.host}${url.pathname}${url.search}`}
							</span>
						</TooltipTrigger>
						<TooltipContent className="font-mono break-all">{webhook.url}</TooltipContent>
					</Tooltip>
				);
			},
		},
		{
			id: "events",
			header: "Events",
			size: 130,
			minSize: 90,
			meta: {
				hideOnMobile: true,
				fit: true,
				cellClassName: "text-[12.5px] whitespace-nowrap text-fg2",
			},
			cell: ({ row: { original: webhook } }) => <CellText text={eventsSummary(webhook.eventTypes)} />,
		},
		{
			id: "deliveries",
			header: `Last ${DELIVERY_TICKS.toString()} deliveries`,
			size: 140,
			minSize: 120,
			cell: ({ row: { original: webhook } }) => <DeliveryTicks workspaceId={workspaceId} webhookId={webhook.id} />,
		},
		{
			id: "created",
			header: "Created",
			size: 130,
			minSize: 90,
			meta: {
				hideOnMobile: true,
				fit: true,
				cellClassName: "font-mono text-[12px] whitespace-nowrap text-fg3",
			},
			cell: ({ row: { original: webhook } }) => <Created webhook={webhook} />,
		},
		{
			id: "menu",
			meta: { pinEnd: true, label: "Actions" },
			cell: ({ row: { original: webhook } }) => (
				<WebhookActions
					menuOnly
					workspaceId={workspaceId}
					workspaceName={workspaceName}
					webhook={webhook}
					onDelete={() => {
						onDelete(webhook);
					}}
					onChanged={onChanged}
				/>
			),
		},
	];
}

const NO_TOKENS: string[] = [];

function DeliveryTicks({ workspaceId, webhookId }: { workspaceId: string; webhookId: string }) {
	const { query, error, counts } = useTokenPage(
		listWebhookDeliveries,
		{ workspaceId, webhookId, installation: workspaceId === "" },
		NO_TOKENS,
		{
			refetchInterval: (q) => (hasPending(q.state.data?.deliveries) ? PENDING_REFRESH_MS : false),
		},
	);
	if (error !== null) return <Unavailable what="deliveries" />;
	if (query.data === undefined) return <Skeleton className="h-4 w-36" />;
	const ticks = tickStrip(query.data.deliveries);
	if (ticks.length === 0) return <span className="text-[12px] text-fg3">No deliveries</span>;
	const errors = counts?.failingCount ?? 0;
	const label = `${formatTotal(errors)} failing`;
	return (
		<span className="flex min-w-0 items-center gap-2.5">
			<span
				role="img"
				aria-label={`${ticks.length.toString()} recent deliveries, ${label} in total`}
				className="flex min-w-0 items-center gap-0.5 overflow-hidden"
			>
				{ticks.map((t) => (
					<i
						key={t.id}
						title={t.tip}
						className={cn("block h-4 min-w-0.5 flex-[0_1_4px] rounded-[1.5px]", TICK_CLASS[t.tick])}
					/>
				))}
			</span>
			{errors > 0 && (
				<span title={label} className="min-w-0 truncate text-[12px] text-warn-fg">
					{label}
				</span>
			)}
		</span>
	);
}
