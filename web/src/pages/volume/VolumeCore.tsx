import { useRef, type KeyboardEvent, type PointerEvent } from "react";

import { nearestLevel } from "./volume-core";

export const CORE_HEIGHT = 350;
const WIDTH = 236;
const LEFT = 40;
const RIGHT = 180;
const MIDDLE = 110;
const TOP = 30;
const BOTTOM = 322;
const HEADROOM = 18;
const RADIUS_X = 70;
const RADIUS_Y = 13;

/**
 * A volume as a glass core with a layer per reading, the picked backup a level in it and a line from that
 * level to its row. Dragging on it or the arrow keys pick another backup.
 */
export function VolumeCore({
	size,
	layers,
	levels,
	picked,
	lineTo,
	valueText,
	onPick,
}: {
	/** The volume's size in bytes. */
	size: number;
	/** What each reading's bytes still come to, oldest first. */
	layers: readonly number[];
	/** The level of each backup, oldest first. */
	levels: readonly number[];
	picked: number;
	/** The height, from the top of the core, of the picked backup's row. */
	lineTo: number;
	valueText: string;
	onPick: (index: number) => void;
}) {
	const draggingRef = useRef(false);
	const y = (bytes: number) => BOTTOM - ((BOTTOM - TOP - HEADROOM) * Math.min(bytes, size)) / size;
	const level = y(levels[picked] ?? 0);
	const slab = (from: number, to: number) =>
		`M${LEFT} ${from} A${RADIUS_X} ${RADIUS_Y} 0 0 0 ${RIGHT} ${from} L${RIGHT} ${to} ` +
		`A${RADIUS_X} ${RADIUS_Y} 0 0 1 ${LEFT} ${to} Z`;

	const drag = (e: PointerEvent<SVGSVGElement>) => {
		const box = e.currentTarget.getBoundingClientRect();
		const at = ((e.clientY - box.top) / box.height) * CORE_HEIGHT;
		const bytes = ((BOTTOM - at) / (BOTTOM - TOP - HEADROOM)) * size;
		onPick(nearestLevel(levels, bytes));
	};
	const press = (e: KeyboardEvent<SVGSVGElement>) => {
		const step = { ArrowUp: 1, ArrowRight: 1, ArrowDown: -1, ArrowLeft: -1 }[e.key];
		if (step === undefined) return;
		e.preventDefault();
		onPick(Math.max(0, Math.min(levels.length - 1, picked + step)));
	};
	const floor = y(layers[0] ?? 0);

	return (
		<svg
			width={WIDTH}
			height={CORE_HEIGHT}
			viewBox={`0 0 ${WIDTH} ${CORE_HEIGHT}`}
			role="slider"
			tabIndex={0}
			aria-label="Backup"
			aria-valuemin={0}
			aria-valuemax={levels.length - 1}
			aria-valuenow={picked}
			aria-valuetext={valueText}
			className="shrink-0 cursor-ns-resize touch-none overflow-visible text-brand select-none"
			onKeyDown={press}
			onPointerDown={(e) => {
				draggingRef.current = true;
				e.currentTarget.setPointerCapture(e.pointerId);
				drag(e);
			}}
			onPointerMove={(e) => {
				if (draggingRef.current) drag(e);
			}}
			onPointerUp={() => {
				draggingRef.current = false;
			}}
			onPointerCancel={() => {
				draggingRef.current = false;
			}}
		>
			<path d={slab(floor, BOTTOM)} fill="currentColor" fillOpacity={0.34} />
			{layers.slice(1).map((bytes, i) => {
				const before = layers[i]!;
				if (bytes <= before) return null;
				const later = bytes > (levels[picked] ?? 0);
				return (
					<path
						key={i}
						data-slot="core-layer"
						data-after-picked={later}
						d={slab(y(before), y(bytes))}
						fill="currentColor"
						fillOpacity={later ? 0.05 : i % 2 === 0 ? 0.3 : 0.2}
						{...(later
							? { stroke: "currentColor", strokeOpacity: 0.35, strokeDasharray: "2 3", strokeWidth: 0.8 }
							: {})}
					/>
				);
			})}
			<ellipse
				cx={MIDDLE}
				cy={level}
				rx={RADIUS_X}
				ry={RADIUS_Y}
				fill="currentColor"
				fillOpacity={0.22}
				stroke="currentColor"
				strokeWidth={1.6}
			/>
			<path
				data-slot="core-line"
				d={`M${RIGHT} ${level} C${RIGHT + 30} ${level} ${WIDTH - 30} ${lineTo} ${WIDTH} ${lineTo}`}
				fill="none"
				stroke="currentColor"
				strokeWidth={1.6}
				className="@max-[672px]:hidden"
			/>
			<g fill="none" stroke="var(--fg)" strokeWidth={2} strokeLinecap="round">
				<ellipse cx={MIDDLE} cy={TOP} rx={RADIUS_X} ry={RADIUS_Y} />
				<path d={`M${LEFT} ${TOP} V${BOTTOM} A${RADIUS_X} ${RADIUS_Y} 0 0 0 ${RIGHT} ${BOTTOM} V${TOP}`} />
			</g>
		</svg>
	);
}
