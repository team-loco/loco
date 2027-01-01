import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { GripVerticalIcon, MoveDiagonal2Icon, SettingsIcon, XIcon } from "lucide-react";
import { parseAsString, useQueryStates } from "nuqs";
import { useRef, useState, type KeyboardEvent, type ReactNode, type Ref } from "react";
import { GridLayout, useContainerWidth, type Layout, type LayoutItem } from "react-grid-layout";
import "react-grid-layout/css/styles.css";

import { Button } from "@/components/design/Button";
import { cn } from "@/lib/utils";

import {
	COLUMNS,
	FILL,
	GAP_PX,
	ROW_PX,
	growPlace,
	inReadingOrder,
	removeWidget,
	makeWay,
	settle,
	stepPlace,
	toLayout,
	withLayout,
} from "./layout";
import { RangeMenu } from "./RangeMenu";
import { SettingsSheet } from "./SettingsSheet";
import { WidgetView } from "./WidgetView";
import { deploysParam, widgetKind, type DashboardScope } from "./widgets";

/** The narrowest grid whose columns can be dragged over: the page stacks its widgets below it. */
const GRID_PX = 896;

const STEPS: Partial<Record<string, readonly [columns: number, rows: number]>> = {
	ArrowLeft: [-1, 0],
	ArrowRight: [1, 0],
	ArrowUp: [0, -1],
	ArrowDown: [0, 1],
};

/** Each widget's name, numbered from the second of its kind. */
function widgetLabels(widgets: readonly DashboardWidget[]): Map<string, string> {
	const seen = new Map<string, number>();
	return new Map(
		widgets.map((widget) => {
			const name = widgetKind(widget)?.name ?? "";
			const count = (seen.get(name) ?? 0) + 1;
			seen.set(name, count);
			return [widget.id, count === 1 ? name : `${name} ${count.toString()}`];
		}),
	);
}

/** The corner a widget is resized from. */
function resizeCorner(_axis: string, ref: Ref<HTMLElement>) {
	return (
		<span
			ref={ref}
			data-slot="resize"
			title="Drag to resize"
			className="absolute right-1 bottom-1 z-10 flex size-7 cursor-nwse-resize touch-none items-center justify-center text-fg3 hover:text-foreground"
		>
			<MoveDiagonal2Icon className="size-4" />
		</span>
	);
}

function WidgetFrame({ toolbar, children }: { toolbar: ReactNode; children: ReactNode }) {
	return (
		<>
			<div inert className={cn("h-full [&>section>div:first-child_a]:invisible", FILL)}>
				{children}
			</div>
			<div className="pointer-events-none absolute -inset-1.5 rounded-card border border-dashed border-line2 group-hover/widget:border-fg4" />
			<div
				data-toolbar
				className="absolute top-1 right-1 z-10 flex cursor-default items-center gap-0.5 rounded-md border border-line bg-background p-0.5"
			>
				{toolbar}
			</div>
		</>
	);
}

function savedFilter(widget: DashboardWidget) {
	return widget.settings.case === "deployments" ? widget.settings.value.filter : undefined;
}

type Edit = (change: (draft: DashboardWidget[]) => DashboardWidget[]) => void;

/** The draft's drawn widgets, each with the controls that move, resize and remove it. */
export function CustomizeGrid({
	widgets,
	scope,
	disabled,
	onEdit,
}: {
	widgets: readonly DashboardWidget[];
	scope: DashboardScope;
	disabled: boolean;
	onEdit: Edit;
}) {
	const { width, containerRef, mounted } = useContainerWidth({ measureBeforeMount: true });
	// The widget whose settings are open.
	const [configuring, setConfiguring] = useState<string>();
	const configured = widgets.find((widget) => widget.id === configuring);
	const deployments = widgets.filter((widget) => widget.settings.case === "deployments");
	const [, setPickedFilters] = useQueryStates(
		Object.fromEntries(deployments.map((widget) => [deploysParam(widget.id, scope), parseAsString])),
		{ history: "replace" },
	);
	const change = (next: DashboardWidget) => {
		// A new saved filter shows over the one picked in the address.
		const previous = widgets.find((widget) => widget.id === next.id);
		if (previous !== undefined && savedFilter(previous) !== savedFilter(next))
			void setPickedFilters({ [deploysParam(next.id, scope)]: null });
		onEdit((draft) => draft.map((widget) => (widget.id === next.id ? next : widget)));
	};
	const labels = widgetLabels(widgets);
	// The widget under the pointer and the layout it was picked up from, which every step of a drag starts at.
	const heldRef = useRef<{ id: string; layout: Layout }>(undefined);
	// The widget the arrow keys move and the layout they started from, until the focus or the pointer starts over.
	const keyedRef = useRef<{ item: LayoutItem; layout: Layout }>(undefined);
	const newCompactor = () => ({
		type: null,
		allowOverlap: false,
		compact: (layout: Layout) => {
			const held = heldRef.current;
			const item = layout.find((one) => one.i === held?.id);
			return held === undefined || item === undefined ? settle(layout) : makeWay(held.layout, item);
		},
	});
	const [compactor, setCompactor] = useState(newCompactor);
	const hold = (_layout: Layout, item: LayoutItem | null) => {
		if (item !== null) heldRef.current = { id: item.i, layout: toLayout(widgets) };
	};
	const letGo = (layout: Layout) => {
		heldRef.current = undefined;
		keyedRef.current = undefined;
		onEdit((draft) => withLayout(draft, settle(layout)));
		// The grid settles its own copy of the layout only for a new compactor, also when the draft stays the same.
		setCompactor(newCompactor);
	};
	// The widget an arrow key last moved or resized, whose place is read out.
	const [keyedId, setKeyedId] = useState<string>();
	const keyed = widgets.find((widget) => widget.id === keyedId);
	const placeable = width >= GRID_PX;
	const onArrow = (id: string) => (event: KeyboardEvent) => {
		const step = STEPS[event.key];
		if (step === undefined) return;
		event.preventDefault();
		const layout = keyedRef.current?.layout ?? toLayout(widgets);
		const from = keyedRef.current?.item ?? layout.find((one) => one.i === id)!;
		const item = event.shiftKey ? growPlace(from, ...step) : stepPlace(layout, from, ...step);
		keyedRef.current = { item, layout };
		setKeyedId(id);
		onEdit((draft) => withLayout(draft, settle(layout, item)));
	};
	const toolbar = (widget: DashboardWidget) => {
		const label = labels.get(widget.id)!;
		const kind = widgetKind(widget);
		return (
			<>
				{placeable && (
					<Button
						variant="ghost"
						size="icon-sm"
						className="cursor-grab"
						disabled={disabled}
						title="Drag to move. Arrow keys move, Shift and arrow keys resize."
						aria-label={`Move ${label}`}
						onFocus={() => {
							keyedRef.current = undefined;
						}}
						onKeyDown={onArrow(widget.id)}
					>
						<GripVerticalIcon />
					</Button>
				)}
				{kind?.followsRange === true && (
					<RangeMenu label={label} widget={widget} scope={scope} disabled={disabled} onChange={change} />
				)}
				{kind?.settings !== undefined && (
					<Button
						variant="ghost"
						size="icon-sm"
						disabled={disabled}
						aria-label={`${label} settings`}
						onClick={() => {
							setConfiguring(widget.id);
						}}
					>
						<SettingsIcon />
					</Button>
				)}
				<Button
					variant="ghost"
					size="icon-sm"
					disabled={disabled}
					aria-label={`Remove ${label}`}
					onClick={() => {
						onEdit((draft) => removeWidget(draft, widget.id));
					}}
				>
					<XIcon />
				</Button>
			</>
		);
	};
	const items = inReadingOrder(widgets).map((widget) => (
		<div
			key={widget.id}
			role="group"
			aria-label={`${labels.get(widget.id)!} widget`}
			className={cn("group/widget relative min-w-0", placeable && !disabled && "cursor-grab active:cursor-grabbing")}
			style={placeable ? undefined : { height: widget.height * (ROW_PX + GAP_PX) - GAP_PX }}
		>
			<WidgetFrame toolbar={toolbar(widget)}>
				<WidgetView widget={widget} scope={scope} />
			</WidgetFrame>
		</div>
	));
	return (
		<div ref={containerRef}>
			<div role="status" className="sr-only">
				{keyed !== undefined &&
					`${labels.get(keyed.id)!}: column ${(keyed.x + 1).toString()}, row ${(keyed.y + 1).toString()}, ${keyed.width.toString()} columns wide, ${keyed.height.toString()} rows tall`}
			</div>
			{mounted && !placeable && (
				<div className="flex flex-col" style={{ gap: GAP_PX }}>
					{items}
				</div>
			)}
			{mounted && placeable && (
				<GridLayout
					className="isolate select-none [&_.react-grid-placeholder]:-z-1! [&_.react-grid-placeholder]:rounded-card [&_.react-grid-placeholder]:bg-fg4! [&_.placeholder-resizing]:hidden [&_.react-draggable-dragging]:rounded-card [&_.react-draggable-dragging]:bg-background"
					width={width}
					layout={toLayout(widgets)}
					gridConfig={{ cols: COLUMNS, rowHeight: ROW_PX, margin: [GAP_PX, GAP_PX], containerPadding: [0, 0] }}
					dragConfig={{
						enabled: !disabled,
						cancel: "[data-slot=resize], [data-toolbar] button:not([aria-label^=Move])",
						threshold: 4,
						enableUserSelectHack: false,
					}}
					resizeConfig={{
						enabled: !disabled,
						handles: ["se"],
						handleComponent: resizeCorner,
						enableUserSelectHack: false,
					}}
					compactor={compactor}
					onDragStart={hold}
					onDragStop={letGo}
					onResizeStart={hold}
					onResizeStop={letGo}
				>
					{items}
				</GridLayout>
			)}
			{configured !== undefined && (
				<SettingsSheet
					label={labels.get(configured.id)!}
					widget={configured}
					scope={scope}
					disabled={disabled}
					onChange={change}
					onClose={() => {
						setConfiguring(undefined);
					}}
				/>
			)}
		</div>
	);
}
