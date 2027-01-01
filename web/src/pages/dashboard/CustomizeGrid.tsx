import {
	DndContext,
	DragOverlay,
	KeyboardSensor,
	MouseSensor,
	TouchSensor,
	useSensor,
	useSensors,
	type Announcements,
	type ClientRect,
	type CollisionDetection,
	type DragMoveEvent,
	type KeyboardCoordinateGetter,
	type UniqueIdentifier,
} from "@dnd-kit/core";
import { SortableContext, useSortable } from "@dnd-kit/sortable";
import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { GripVerticalIcon, SettingsIcon, XIcon } from "lucide-react";
import { MotionConfig, motion, useReducedMotion, type MotionStyle } from "motion/react";
import { parseAsString, useQueryStates } from "nuqs";
import { useRef, useState, type ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { cn } from "@/lib/utils";

import { ROW_SECTION, dropOver, isTile, moveWidget, removeWidget, resizeWidget, spans, type Drop } from "./layout";
import { RangeMenu } from "./RangeMenu";
import { ResizeHandle, type Pull } from "./ResizeHandle";
import { SettingsSheet } from "./SettingsSheet";
import { WidgetView } from "./WidgetView";
import { deploysParam, widgetKind, type DashboardScope } from "./widgets";

/** The grid lays out the order a drop would give, so the sortable moves nothing itself. */
const holdStill = () => null;

const measuredOnce = { disabled: true };

const SLIDE = { type: "spring", duration: 0.35, bounce: 0.1 } as const;

const ORDER_STEPS: Partial<Record<string, number>> = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 };

/**
 * Where a drag would drop: the place nearest the pointer, or the one the arrow keys stepped to in reading order, which
 * reaches every place whatever the sizes. Places are measured once, as the drag starts, so the widgets sliding under a
 * still pointer never change the answer.
 */
function dropPlace() {
	let stepped: UniqueIdentifier | undefined;
	const step: KeyboardCoordinateGetter = (event, { context: { active, over, collisionRect, droppableRects } }) => {
		const by = ORDER_STEPS[event.code];
		if (by === undefined) return undefined;
		event.preventDefault();
		const items = (active?.data.current?.["sortable"] as { items: UniqueIdentifier[] } | undefined)?.items ?? [];
		const next = items[items.indexOf(over?.id ?? active?.id ?? "") + by];
		const target = next === undefined ? undefined : droppableRects.get(next);
		if (target === undefined || collisionRect === null) return undefined;
		stepped = next;
		// The lifted copy goes to the middle of the place.
		return {
			x: target.left + (target.width - collisionRect.width) / 2,
			y: target.top + (target.height - collisionRect.height) / 2,
		};
	};
	const detect: CollisionDetection = ({ active, pointerCoordinates, droppableRects }) => {
		if (pointerCoordinates === null) return [{ id: stepped ?? active.id }];
		const { x, y } = pointerCoordinates;
		const distance = ({ left, right, top, bottom }: ClientRect) =>
			Math.hypot(Math.max(left - x, 0, x - right), Math.max(top - y, 0, y - bottom));
		return [...droppableRects]
			.toSorted(([, a], [, b]) => distance(a) - distance(b))
			.map(([id, rect]) => ({ id, data: { pointer: { x, y }, rect } }));
	};
	const reset = () => {
		stepped = undefined;
	};
	return { step, detect, reset };
}

const sameDrop = (a: Drop | undefined, b: Drop | undefined) => a?.besideId === b?.besideId && a?.side === b?.side;

/** Each widget's name, numbered from the second of its kind. */
function widgetLabels(widgets: readonly DashboardWidget[]): Map<UniqueIdentifier, string> {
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

function announcements(labels: Map<UniqueIdentifier, string>): Announcements {
	const label = (id: UniqueIdentifier) => labels.get(id) ?? "";
	return {
		onDragStart: ({ active }) => `Picked up ${label(active.id)}.`,
		// Nothing while over itself, which would replace the pick-up message.
		onDragOver: ({ active, over }) =>
			over === null || over.id === active.id ? undefined : `${label(active.id)} is at the place of ${label(over.id)}.`,
		onDragEnd: ({ active, over }) =>
			over === null ? undefined : `${label(active.id)} dropped at the place of ${label(over.id)}.`,
		onDragCancel: ({ active }) => `${label(active.id)} was not moved.`,
	};
}

function Cell({
	widget,
	label,
	span,
	startsRow,
	order,
	arrangement,
	disabled,
	onResize,
	onRemove,
	controls,
	children,
}: {
	widget: DashboardWidget;
	label: string;
	span: number;
	startsRow: boolean;
	/** The widget's place in the grid. */
	order: number;
	/** Every widget's place and width as one string; the widget slides when it changes. */
	arrangement: string;
	disabled: boolean;
	onResize: (columns: number) => void;
	onRemove: () => void;
	/** The controls that change what the widget shows. */
	controls: ReactNode;
	children: ReactNode;
}) {
	const { setNodeRef, setActivatorNodeRef, attributes, listeners, isDragging } = useSortable({
		id: widget.id,
		disabled,
		resizeObserverConfig: measuredOnce,
	});
	const [pull, setPull] = useState<Pull>();
	const drawnColumns = span / 5;
	// How far the dragged corner is past the widget's own edge, which moves in whole columns.
	const stretchPx = pull === undefined ? 0 : (pull.columns - drawnColumns) * pull.columnPx;
	return (
		<motion.div
			ref={setNodeRef}
			layout="position"
			layoutDependency={arrangement}
			role="group"
			aria-label={`${label} widget`}
			className={cn(
				"relative col-span-full min-w-0 p-1.5 @4xl:[grid-column:var(--start)_/_span_var(--span)]",
				isTile(widget) && "@lg:col-span-30",
				pull !== undefined && "z-10",
			)}
			style={{ "--start": startsRow ? 1 : "auto", "--span": span, order } as MotionStyle}
		>
			<div className={cn("flex h-full flex-col gap-1 border border-transparent p-2", isDragging && "opacity-30")}>
				<div className="@container flex items-center justify-between">
					<Button
						ref={setActivatorNodeRef}
						variant="ghost"
						size="icon-sm"
						className="cursor-grab touch-none"
						aria-label={`Move ${label}`}
						{...attributes}
						{...listeners}
					>
						<GripVerticalIcon />
					</Button>
					<div className="flex items-center gap-1">
						{controls}
						<Button
							variant="ghost"
							size="icon-sm"
							disabled={disabled}
							aria-label={`Remove ${label}`}
							onClick={onRemove}
						>
							<XIcon />
						</Button>
					</div>
				</div>
				<div inert className={cn("min-w-0 flex-1", ROW_SECTION)}>
					{children}
				</div>
			</div>
			<div
				className={cn(
					"pointer-events-none absolute inset-1.5 z-10 rounded-card border border-dashed border-line2",
					pull === undefined ? "transition-[right] duration-200 motion-reduce:transition-none" : "border-fg3",
					isDragging && "border-solid bg-foreground/5",
				)}
				style={{ right: `calc(0.375rem - ${stretchPx.toString()}px)` }}
			>
				{/* Stacked widgets fill the width whatever their columns. */}
				<div className="pointer-events-auto absolute right-2 bottom-2 hidden @4xl:flex">
					<ResizeHandle
						label={label}
						columns={widget.columns}
						drawnColumns={drawnColumns}
						disabled={disabled}
						onResize={onResize}
						onPull={setPull}
					/>
				</div>
			</div>
		</motion.div>
	);
}

/** The copy of a widget that follows the pointer. */
function Lifted({ children }: { children: ReactNode }) {
	return (
		<div inert className="h-full cursor-grabbing p-1.5">
			<div className="flex h-full flex-col gap-1 overflow-hidden rounded-card border border-line2 bg-background p-2 shadow-overlay">
				<Button variant="ghost" size="icon-sm">
					<GripVerticalIcon />
				</Button>
				<div className={cn("min-w-0 flex-1", ROW_SECTION)}>{children}</div>
			</div>
		</div>
	);
}

function savedFilter(widget: DashboardWidget) {
	return widget.settings.case === "deployments" ? widget.settings.value.filter : undefined;
}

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
	onEdit: (change: (draft: DashboardWidget[]) => DashboardWidget[]) => void;
}) {
	const [place] = useState(dropPlace);
	const sensors = useSensors(
		useSensor(MouseSensor, { activationConstraint: { distance: 4 } }),
		useSensor(TouchSensor, { activationConstraint: { delay: 250, tolerance: 5 } }),
		useSensor(KeyboardSensor, { coordinateGetter: place.step }),
	);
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
	// The widget being dragged, and where it goes.
	const [drag, setDrag] = useState<{ id: string; drop: Drop | undefined }>();
	const gridRef = useRef<HTMLDivElement>(null);
	const drawnSpans = spans(widgets);
	const aim = ({ active, collisions }: DragMoveEvent) => {
		const nearest = collisions?.[0];
		if (nearest === undefined) return;
		const id = String(active.id);
		const overId = String(nearest.id);
		const { pointer, rect } = (nearest.data ?? {}) as { pointer?: { x: number; y: number }; rect?: ClientRect };
		const columnsPx = (gridRef.current!.clientWidth * drawnSpans[widgets.findIndex((w) => w.id === overId)]!) / 60;
		const aimed = pointer !== undefined &&
			rect !== undefined && {
				left: pointer.x < rect.left + rect.width / 2,
				top: pointer.y < rect.top + rect.height / 2,
				stacked: rect.width > columnsPx + 1,
			};
		const drop = dropOver(widgets, id, overId, aimed || undefined);
		setDrag((current) => (sameDrop(current?.drop, drop) ? current : { id, drop }));
	};
	const lifted = widgets.find((widget) => widget.id === drag?.id);
	const placed = drag?.drop === undefined ? widgets : moveWidget(widgets, drag.id, drag.drop);
	const shares = spans(placed);
	const places = new Map(placed.map(({ id, startsRow }, i) => [id, { order: i, span: shares[i]!, startsRow }]));
	const arrangement = placed
		.map((widget) => `${widget.id}:${widget.columns.toString()}:${String(widget.startsRow)}`)
		.join();
	const reducedMotion = useReducedMotion();
	return (
		<DndContext
			sensors={sensors}
			collisionDetection={place.detect}
			accessibility={{ announcements: announcements(labels) }}
			onDragStart={({ active }) => {
				place.reset();
				setDrag({ id: String(active.id), drop: undefined });
			}}
			onDragMove={aim}
			onDragCancel={() => {
				setDrag(undefined);
			}}
			onDragEnd={() => {
				setDrag(undefined);
				if (drag?.drop === undefined) return;
				// Widgets of a kind this version cannot draw stay in the layout, last.
				onEdit((draft) => [...placed, ...draft.filter((widget) => !places.has(widget.id))]);
			}}
		>
			<SortableContext items={widgets.map((widget) => widget.id)} strategy={holdStill}>
				<MotionConfig reducedMotion="user" transition={SLIDE}>
					<div className="@container">
						<div ref={gridRef} data-columns className="-m-1.5 grid grid-cols-60">
							{widgets.map((widget) => (
								<Cell
									key={widget.id}
									widget={widget}
									label={labels.get(widget.id)!}
									{...places.get(widget.id)!}
									arrangement={arrangement}
									disabled={disabled}
									onResize={(columns) => {
										onEdit((draft) => resizeWidget(draft, widget.id, columns));
									}}
									onRemove={() => {
										onEdit((draft) => removeWidget(draft, widget.id));
									}}
									controls={
										<>
											{widgetKind(widget)?.followsRange === true && (
												<RangeMenu
													label={labels.get(widget.id)!}
													widget={widget}
													scope={scope}
													disabled={disabled}
													onChange={change}
												/>
											)}
											{widgetKind(widget)?.settings !== undefined && (
												<Button
													variant="ghost"
													size="icon-sm"
													disabled={disabled}
													aria-label={`${labels.get(widget.id)!} settings`}
													onClick={() => {
														setConfiguring(widget.id);
													}}
												>
													<SettingsIcon />
												</Button>
											)}
										</>
									}
								>
									<WidgetView widget={widget} scope={scope} />
								</Cell>
							))}
						</div>
					</div>
				</MotionConfig>
			</SortableContext>
			<DragOverlay {...(reducedMotion === true && { dropAnimation: null })}>
				{lifted !== undefined && (
					<Lifted>
						<WidgetView widget={lifted} scope={scope} />
					</Lifted>
				)}
			</DragOverlay>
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
		</DndContext>
	);
}
