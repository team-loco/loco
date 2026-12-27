import {
	closestCenter,
	DndContext,
	KeyboardSensor,
	MouseSensor,
	TouchSensor,
	useSensor,
	useSensors,
	type Announcements,
	type UniqueIdentifier,
} from "@dnd-kit/core";
import { SortableContext, sortableKeyboardCoordinates, useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { GripVerticalIcon, XIcon } from "lucide-react";
import type { CSSProperties, ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { Stepper } from "@/components/design/Stepper";
import { cn } from "@/lib/utils";

import { MIN_COLUMNS, ROW_COLUMNS, moveWidget, removeWidget, resizeWidget, spans } from "./layout";
import { WidgetView } from "./WidgetView";
import { widgetKind, type DashboardScope } from "./widgets";

/** Widgets stay in place during a drag: their sizes differ, so a preview of the new order would overlap them. */
const holdStill = () => null;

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
	children,
}: {
	widget: DashboardWidget;
	label: string;
	span: number;
	disabled: boolean;
	onResize: (columns: number) => void;
	onRemove: () => void;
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
			className={cn("relative col-span-full min-w-0 p-2 @3xl:[grid-column:span_var(--span)]", isDragging && "z-30")}
			style={{ "--span": span, transform: CSS.Translate.toString(transform) } as CSSProperties}
		>
			<div
				className={cn(
					"flex h-full flex-col gap-2 rounded-card border border-dashed border-line2 p-2",
					isDragging && "bg-background opacity-90 shadow-overlay",
					isOver && !isDragging && "border-solid border-foreground bg-panel2",
				)}
			>
				<div className="flex flex-wrap items-center justify-between gap-2">
					<span className="flex min-w-[min(130px,100%)] flex-1 items-center gap-1.5">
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
						<span className="min-w-0 truncate text-[13px] text-fg2" title={label}>
							{label}
						</span>
					</span>
					<span className="ml-auto flex items-center gap-1.5">
						<span className="text-[12px] text-fg3" aria-hidden="true">
							Width
						</span>
						<Stepper
							label={`${label} width`}
							value={widget.columns}
							min={MIN_COLUMNS}
							max={ROW_COLUMNS}
							disabled={disabled}
							onChange={onResize}
						/>
						<Button
							variant="ghost"
							size="icon-sm"
							disabled={disabled}
							aria-label={`Remove ${label}`}
							onClick={onRemove}
						>
							<XIcon />
						</Button>
					</span>
				</div>
				<div inert className="min-w-0 flex-1 [&>section>div:first-child]:min-h-9">
					{children}
				</div>
			</div>
		</div>
	);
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
		useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
	);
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
					<div className="-m-2 grid grid-cols-1 @3xl:grid-cols-[repeat(60,minmax(0,1fr))]">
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
							>
								<WidgetView widget={widget} scope={scope} />
							</Cell>
						))}
					</div>
				</div>
			</SortableContext>
		</DndContext>
	);
}
