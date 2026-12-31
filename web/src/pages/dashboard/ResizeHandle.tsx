import { MoveDiagonal2Icon } from "lucide-react";
import { useRef, useState } from "react";

import { cn } from "@/lib/utils";

import { MIN_COLUMNS, ROW_COLUMNS } from "./layout";

const KEY_STEPS: Partial<Record<string, number>> = { ArrowLeft: -1, ArrowRight: 1 };

interface Drag {
	x: number;
	columns: number;
	columnPx: number;
}

/** The corner that sets a widget's width in whole columns, by dragging or with the arrow keys. */
export function ResizeHandle({
	label,
	columns,
	disabled,
	onResize,
}: {
	label: string;
	columns: number;
	disabled: boolean;
	onResize: (columns: number) => void;
}) {
	const dragRef = useRef<Drag | null>(null);
	const [dragging, setDragging] = useState(false);
	const width = `${columns.toString()} of ${ROW_COLUMNS.toString()} columns`;
	const resize = (next: number) => {
		const clamped = Math.min(ROW_COLUMNS, Math.max(MIN_COLUMNS, next));
		if (!disabled && clamped !== columns) onResize(clamped);
	};
	const end = () => {
		dragRef.current = null;
		setDragging(false);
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
				className="flex size-7 cursor-ew-resize touch-none items-center justify-center rounded-md text-fg3 outline-none hover:bg-panel2 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
				onKeyDown={(event) => {
					const step = KEY_STEPS[event.key];
					if (step === undefined) return;
					event.preventDefault();
					resize(columns + step);
				}}
				onPointerDown={(event) => {
					const grid = event.currentTarget.closest("[data-columns]");
					if (disabled || grid === null) return;
					event.preventDefault();
					event.currentTarget.setPointerCapture(event.pointerId);
					dragRef.current = { x: event.clientX, columns, columnPx: grid.clientWidth / ROW_COLUMNS };
					setDragging(true);
				}}
				onPointerMove={(event) => {
					const from = dragRef.current;
					if (from !== null) resize(from.columns + Math.round((event.clientX - from.x) / from.columnPx));
				}}
				onLostPointerCapture={end}
			>
				<MoveDiagonal2Icon className="size-4" />
			</div>
		</div>
	);
}
