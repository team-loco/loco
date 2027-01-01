import { MoveDiagonal2Icon } from "lucide-react";
import { useRef, useState } from "react";

import { cn } from "@/lib/utils";

import { MIN_COLUMNS, ROW_COLUMNS } from "./layout";

const KEY_STEPS: Partial<Record<string, number>> = { ArrowLeft: -1, ArrowRight: 1 };

interface Drag {
	x: number;
	/** The columns the widget covered as the drag started. */
	drawn: number;
	columnPx: number;
}

/** A dragged corner: how many columns from the widget's left edge, and how wide a column is. */
export interface Pull {
	columns: number;
	columnPx: number;
}

/** The corner that sets a widget's width in whole columns, by dragging or with the arrow keys. */
export function ResizeHandle({
	label,
	columns,
	drawnColumns,
	disabled,
	onResize,
	onPull,
}: {
	label: string;
	columns: number;
	/** The columns the widget covers: a tile in a row of five covers fewer than its own. */
	drawnColumns: number;
	disabled: boolean;
	onResize: (columns: number) => void;
	/** Where the dragged corner is; undefined once let go. */
	onPull: (pull: Pull | undefined) => void;
}) {
	const dragRef = useRef<Drag | null>(null);
	const [dragging, setDragging] = useState(false);
	const width = `${columns.toString()} of ${ROW_COLUMNS.toString()} columns`;
	const clamp = (next: number) => Math.min(ROW_COLUMNS, Math.max(MIN_COLUMNS, next));
	const resize = (next: number) => {
		if (!disabled && next !== columns) onResize(next);
	};
	const end = () => {
		dragRef.current = null;
		setDragging(false);
		onPull(undefined);
	};
	return (
		<div className="group/resize flex items-center gap-2">
			<span
				aria-hidden="true"
				className={cn(
					"invisible rounded-md border border-line bg-background px-2 py-0.5 text-[12px] text-fg2 tabular-nums group-focus-within/resize:visible",
					dragging && "visible",
				)}
			>
				{width}
			</span>
			<div
				role="slider"
				tabIndex={disabled ? -1 : 0}
				aria-label={`Resize ${label}`}
				aria-orientation="horizontal"
				aria-disabled={disabled}
				aria-valuenow={columns}
				aria-valuemin={MIN_COLUMNS}
				aria-valuemax={ROW_COLUMNS}
				aria-valuetext={width}
				title="Drag to resize"
				className="flex size-7 cursor-ew-resize touch-none items-center justify-center rounded-md text-fg3 outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
				onKeyDown={(event) => {
					const step = KEY_STEPS[event.key];
					if (step === undefined) return;
					event.preventDefault();
					resize(clamp(columns + step));
				}}
				onPointerDown={(event) => {
					const grid = event.currentTarget.closest("[data-columns]");
					if (disabled || grid === null) return;
					event.preventDefault();
					event.currentTarget.setPointerCapture(event.pointerId);
					dragRef.current = { x: event.clientX, drawn: drawnColumns, columnPx: grid.clientWidth / ROW_COLUMNS };
					setDragging(true);
				}}
				onPointerMove={(event) => {
					const from = dragRef.current;
					if (from === null) return;
					const reached = from.drawn + (event.clientX - from.x) / from.columnPx;
					const least = Math.min(MIN_COLUMNS, from.drawn);
					const pulled = Math.min(ROW_COLUMNS, Math.max(least, reached));
					resize(clamp(Math.round(pulled)));
					onPull({ columns: pulled, columnPx: from.columnPx });
				}}
				onLostPointerCapture={end}
			>
				<MoveDiagonal2Icon className="size-4" />
			</div>
		</div>
	);
}
