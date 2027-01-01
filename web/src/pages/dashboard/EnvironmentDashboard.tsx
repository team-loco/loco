import { getPreferences } from "@gen/loco/user/v1/user-UserService_connectquery";
import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { DownloadIcon, LayoutGridIcon, LinkIcon, PlusIcon } from "lucide-react";
import { lazy, Suspense, useState, type ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { PageHeader, Section } from "@/components/design/Page";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { SaveBar } from "@/components/design/SaveBar";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { useCopy } from "@/hooks/useCopy";
import { getErrorMessage } from "@/lib/error-handler";
import { useDashboardLayout } from "@/lib/preferences";
import { PENDING_LAYOUT_KEY } from "@/lib/shared-layout";
import { toast } from "@/lib/toast";
import { useStoredJSON } from "@/lib/useStorage";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";

import { AddWidgetSheet } from "./AddWidgetSheet";
import { CustomizeGrid } from "./CustomizeGrid";
import { DashboardSkeleton } from "./DashboardSkeleton";
import { addBelow, countChanges } from "./layout";
import { AllocationError, RangeSwitch, TrafficError, useRange } from "./Totals";
import { hasLogQuery, layoutLink } from "./share-link";
import { usePickedFilters } from "./usePickedFilters";
import { WidgetGrid } from "./WidgetGrid";
import { widgetKind, type DashboardScope } from "./widgets";

// Reading a link brings the validator with it, which only an import needs.
const ImportDialog = lazy(async () => ({ default: (await import("./ImportDialog")).ImportDialog }));

const parseLink = (value: unknown) => (typeof value === "string" ? value : null);

interface Draft {
	base: DashboardWidget[];
	widgets: DashboardWidget[];
	/** The widgets the person moved or resized. */
	placed: ReadonlySet<string>;
	picked: Record<string, string | null>;
}

/** One environment's dashboard in the person's layout, and the mode that edits it. */
export function EnvironmentDashboard({ scope, newResource }: { scope: DashboardScope; newResource: ReactNode }) {
	const { saved, defaults, error, refetch, save } = useDashboardLayout(scope.environmentId);
	// Set while customizing: the layout the person started from, theirs, and the filters picked then.
	const [draft, setDraft] = useState<Draft>();
	const [adding, setAdding] = useState(false);
	const [confirmingReset, setConfirmingReset] = useState(false);
	const { spanMs } = useRange(scope);
	const [picked, setPicked] = usePickedFilters([...(saved ?? []), ...(draft?.widgets ?? [])]);
	// A link opened in this tab waits in session storage until it is imported or refused.
	const [opened, setOpened] = useStoredJSON(PENDING_LAYOUT_KEY, parseLink, "session");
	// Set while importing: what the link field holds.
	const [typed, setTyped] = useState<string>();
	const [, copy] = useCopy();

	if (saved === undefined) {
		return (
			<>
				<PageHeader title="Dashboard" actions={newResource} />
				{error === null ? (
					<DashboardSkeleton />
				) : (
					<ErrorState error={error} what="the dashboard layout" rpc={getPreferences} onRetry={refetch} />
				)}
			</>
		);
	}

	const widgets = draft?.widgets ?? saved;
	const drawn = widgets.filter((widget) => widgetKind(widget) !== undefined);
	const ranged = drawn.filter((widget) => widgetKind(widget)?.followsRange === true);
	const measured = ranged.filter((widget) => widgetKind(widget)?.tile === true);
	// The header offers a range while a widget has none of its own.
	const followsRange = ranged.some((widget) => widget.rangeSeconds === undefined);
	const firstDeploymentsId = drawn.find((widget) => widget.settings.case === "deployments")?.id;
	const pageScope = { ...scope, rangeMs: followsRange ? spanMs : undefined, firstDeploymentsId };
	const changes = draft === undefined ? 0 : countChanges(draft.base, draft.widgets, draft.placed);
	const busy = save.isPending;

	const edit = (change: (current: DashboardWidget[]) => DashboardWidget[]) => {
		setDraft((current) => current && { ...current, widgets: change(current.widgets) });
	};
	const place = (id: string, change: (current: DashboardWidget[]) => DashboardWidget[]) => {
		setDraft(
			(current) =>
				current && { ...current, widgets: change(current.widgets), placed: new Set([...current.placed, id]) },
		);
	};
	const customize = () => {
		setDraft((current) => current ?? { base: saved, widgets: saved, placed: new Set<string>(), picked });
	};
	const leave = () => {
		save.reset();
		setDraft(undefined);
	};
	// Puts the address back as it was, with the layout.
	const discard = () => {
		if (draft !== undefined) void setPicked(draft.picked);
		leave();
	};
	const startAdding = () => {
		customize();
		setAdding(true);
	};
	const importing = typed ?? opened;
	const closeImport = () => {
		save.reset();
		setTyped(undefined);
		setOpened(() => null);
	};
	const copyLink = () => {
		const link = layoutLink(window.location.origin, saved);
		if (link === undefined) {
			toast.error("This layout is too large to share as a link.");
			return;
		}
		const without = saved.some(hasLogQuery) ? "Log queries are not in the link." : undefined;
		copy("layout", link, "Link copied", without);
	};
	// The import dialog shows its own failed save.
	const failedOutsideImport = save.error !== null && importing === null;
	const showsSaveBar = changes > 0 || failedOutsideImport;
	const saveError = save.error !== null && (
		<Notice
			tone="bad"
			title={save.variables === undefined ? "Couldn’t reset your layout" : "Couldn’t save your layout"}
		>
			{getErrorMessage(save.error, "The request failed.")}
		</Notice>
	);

	const actions = (
		<div className="flex flex-wrap items-center gap-2">
			{followsRange && <RangeSwitch scope={scope} />}
			{draft === undefined ? (
				<>
					<DropdownMenu>
						<Tooltip>
							<TooltipTrigger
								render={
									<DropdownMenuTrigger
										render={<Button variant="outline" size="icon" aria-label="Dashboard actions" className="size-8" />}
									/>
								}
							>
								<LayoutGridIcon className="size-4" />
							</TooltipTrigger>
							<TooltipContent>Dashboard</TooltipContent>
						</Tooltip>
						<DropdownMenuContent align="end" className="w-auto min-w-[200px]">
							<DropdownMenuItem onClick={customize}>
								<LayoutGridIcon />
								Customize
							</DropdownMenuItem>
							<DropdownMenuSeparator />
							{saved.length > 0 && (
								<DropdownMenuItem onClick={copyLink}>
									<LinkIcon />
									Copy link
								</DropdownMenuItem>
							)}
							<DropdownMenuItem
								onClick={() => {
									save.reset();
									setTyped("");
								}}
							>
								<DownloadIcon />
								Import
							</DropdownMenuItem>
						</DropdownMenuContent>
					</DropdownMenu>
					{newResource}
				</>
			) : (
				<>
					<Button
						variant="outline"
						disabled={busy}
						onClick={() => {
							setConfirmingReset(true);
						}}
					>
						Reset to default
					</Button>
					<Button variant="outline" disabled={busy} onClick={startAdding}>
						<PlusIcon />
						Add widget
					</Button>
					{changes === 0 && (
						<Button disabled={busy} onClick={discard}>
							Done
						</Button>
					)}
				</>
			)}
		</div>
	);

	return (
		<>
			<PageHeader title="Dashboard" actions={actions} />
			{measured.length > 0 && <TrafficError widgets={measured} scope={scope} />}
			{drawn.some((widget) => widget.settings.case === "allocated") && <AllocationError scope={scope} />}
			{drawn.length === 0 ? (
				<Section>
					<EmptyState
						title="No widgets"
						action={
							<Button variant="outline" disabled={busy} onClick={startAdding}>
								<PlusIcon />
								Add widget
							</Button>
						}
					/>
				</Section>
			) : draft === undefined ? (
				<WidgetGrid widgets={drawn} scope={pageScope} />
			) : (
				<CustomizeGrid widgets={drawn} scope={pageScope} disabled={busy} onEdit={edit} onPlace={place} />
			)}
			{showsSaveBar && (
				<div className="sticky bottom-4 z-20 flex flex-col gap-2">
					{saveError}
					{draft !== undefined && changes > 0 && (
						<SaveBar
							count={changes}
							saving={busy}
							disabledReason={null}
							onDiscard={discard}
							onSave={() => {
								save.mutate(draft.widgets, { onSuccess: leave });
							}}
						/>
					)}
				</div>
			)}
			{draft === undefined && importing !== null && (
				<Suspense>
					<ImportDialog
						link={importing}
						current={saved}
						scope={scope}
						saving={busy}
						error={saveError}
						onLink={setTyped}
						onImport={(next) => {
							// Only the dialog holds the link from here, so loading the page again cannot import it twice.
							setTyped(importing);
							setOpened(() => null);
							save.mutate(next, {
								onSuccess: () => {
									closeImport();
									toast.success("Layout imported");
								},
							});
						}}
						onClose={closeImport}
					/>
				</Suspense>
			)}
			{draft !== undefined && (
				<AddWidgetSheet
					open={adding}
					onOpenChange={setAdding}
					templates={defaults.filter((widget) => widgetKind(widget) !== undefined)}
					draft={draft.widgets}
					onAdd={(template) => {
						edit((current) => addBelow(current, [{ ...template, x: 0, y: 0, id: crypto.randomUUID() }]));
					}}
				/>
			)}
			<ConfirmDialog
				open={confirmingReset}
				title="Reset to the default layout?"
				description={
					<>
						Your saved layout for <InlineCode>{scope.envName}</InlineCode> is replaced by the default one. Unsaved
						changes are discarded.
					</>
				}
				confirmLabel="Reset layout"
				onConfirm={() => {
					setConfirmingReset(false);
					save.mutate(undefined, {
						onSuccess: () => {
							void setPicked(null);
							leave();
						},
					});
				}}
				onClose={() => {
					setConfirmingReset(false);
				}}
			/>
			<LeaveGuard dirty={changes > 0} what="your dashboard layout" />
		</>
	);
}
