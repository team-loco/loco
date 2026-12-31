import {
	closestCenter,
	DndContext,
	KeyboardSensor,
	MouseSensor,
	TouchSensor,
	useSensor,
	useSensors,
	type Announcements,
	type KeyboardCoordinateGetter,
	type UniqueIdentifier,
} from "@dnd-kit/core";
import { SortableContext, useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { GripVerticalIcon, SettingsIcon, XIcon } from "lucide-react";
import { parseAsString, useQueryStates } from "nuqs";
import { useState, type CSSProperties, type ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { cn } from "@/lib/utils";

import { ROW_SECTION, isTile, moveWidget, removeWidget, resizeWidget, spans } from "./layout";
import { RangeMenu } from "./RangeMenu";
import { ResizeHandle } from "./ResizeHandle";
import { SettingsSheet } from "./SettingsSheet";
import { WidgetView } from "./WidgetView";
import { deploysParam, widgetKind, type DashboardScope } from "./widgets";

/** Widgets stay in place during a drag: their sizes differ, so a preview of the new order would overlap them. */
const holdStill = () => null;

const ORDER_STEPS: Partial<Record<string, number>> = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 };

/** The arrow keys step through the widgets in reading order, which reaches every place whatever the sizes. */
const stepInOrder: KeyboardCoordinateGetter = (event, { context: { active, over, collisionRect, droppableRects } }) => {
	const step = ORDER_STEPS[event.code];
	if (step === undefined) return undefined;
	event.preventDefault();
	const items = (active?.data.current?.["sortable"] as { items: UniqueIdentifier[] } | undefined)?.items ?? [];
	const next = items[items.indexOf(over?.id ?? active?.id ?? "") + step];
	const target = next === undefined ? undefined : droppableRects.get(next);
	if (target === undefined || collisionRect === null) return undefined;
	// Centred on the target, so that it is the widget the drag is over.
	return {
		x: target.left + (target.width - collisionRect.width) / 2,
		y: target.top + (target.height - collisionRect.height) / 2,
	};
};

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
	disabled,
	onResize,
	onRemove,
	controls,
	children,
}: {
	widget: DashboardWidget;
	label: string;
	span: number;
	disabled: boolean;
	onResize: (columns: number) => void;
	onRemove: () => void;
	/** The controls that change what the widget shows. */
	controls: ReactNode;
	children: ReactNode;
}) {
	const { setNodeRef, setActivatorNodeRef, attributes, listeners, transform, isDragging, isOver } = useSortable({
		id: widget.id,
		disabled,
	});
	return (
		<div
			ref={setNodeRef}
			role="group"
			aria-label={`${label} widget`}
			className={cn(
				"relative col-span-full min-w-0 p-1.5 @4xl:[grid-column:span_var(--span)]",
				isTile(widget) && "@lg:col-span-30",
				isDragging && "z-30",
			)}
			style={{ "--span": span, transform: CSS.Translate.toString(transform) } as CSSProperties}
		>
			<div
				className={cn(
					"flex h-full flex-col gap-1 rounded-card border border-dashed border-line2 p-2",
					isDragging && "bg-background shadow-overlay",
					isOver && !isDragging && "border-solid border-foreground bg-panel2",
				)}
			>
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
				{/* Stacked widgets fill the width whatever their columns. */}
				<div className="absolute right-2 bottom-2 z-10 hidden @4xl:flex">
					<ResizeHandle label={label} columns={widget.columns} disabled={disabled} onResize={onResize} />
				</div>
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
	const sensors = useSensors(
		useSensor(MouseSensor, { activationConstraint: { distance: 4 } }),
		useSensor(TouchSensor, { activationConstraint: { delay: 250, tolerance: 5 } }),
		useSensor(KeyboardSensor, { coordinateGetter: stepInOrder }),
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
	const shares = spans(widgets);
	return (
		<DndContext
			sensors={sensors}
			collisionDetection={closestCenter}
			accessibility={{ announcements: announcements(labels) }}
			onDragEnd={({ active, over }) => {
				if (over !== null) onEdit((draft) => moveWidget(draft, String(active.id), String(over.id)));
			}}
		>
			<SortableContext items={widgets.map((widget) => widget.id)} strategy={holdStill}>
				<div className="@container">
					<div data-columns className="-m-1.5 grid grid-cols-60">
						{widgets.map((widget, i) => (
							<Cell
								key={widget.id}
								widget={widget}
								label={labels.get(widget.id)!}
								span={shares[i]!}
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
			</SortableContext>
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
