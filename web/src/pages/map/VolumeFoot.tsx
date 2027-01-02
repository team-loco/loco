import { Link } from "react-router";

import { VolumeTank } from "@/components/design/VolumeTank";
import { cn } from "@/lib/utils";

import type { MapSize, Point } from "./geometry";

const HEIGHT = 24;

/** What a volume's footer row shows. */
function Face({ name }: { name: string }) {
	return (
		<>
			<VolumeTank className="w-2.5 text-brand" strokeWidth={2} />
			<span className="truncate font-mono text-[11px] text-fg2">{name}</span>
			<span className="ml-auto text-[10.5px] text-fg3">Volume</span>
		</>
	);
}

/** The volume docked under a box: writers pick it up, others follow it to its page. */
export function VolumeFoot({
	boxId,
	volumeId,
	name,
	at,
	size,
	faded,
	held,
	href,
	onPickUp,
}: {
	boxId: string;
	volumeId: string;
	name: string;
	at: Point;
	size: MapSize;
	faded: boolean;
	/** The volume is picked up. */
	held: boolean;
	href: string;
	onPickUp: ((volumeId: string) => void) | undefined;
}) {
	const className = cn(
		"absolute z-1 flex items-center gap-1.5 rounded-b-control border-t border-line bg-raise px-3 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring",
		faded && "opacity-30",
		held && "opacity-40",
	);
	const style = { left: at.x, top: at.y + size.height - HEIGHT, width: size.width, height: HEIGHT };
	if (onPickUp === undefined)
		return (
			<Link to={href} aria-label={`Volume ${name}`} data-dock={boxId} className={className} style={style}>
				<Face name={name} />
			</Link>
		);
	return (
		<button
			type="button"
			aria-label={`Move volume ${name}`}
			aria-pressed={held}
			data-volume={volumeId}
			data-dock={boxId}
			className={cn(className, "cursor-grab")}
			style={style}
			onClick={() => {
				onPickUp(volumeId);
			}}
		>
			<Face name={name} />
		</button>
	);
}

/** Under a box while a volume is held: where a drop attaches it, or why it can't. */
export function Socket({
	boxId,
	at,
	size,
	allowed,
	label,
	onDrop,
}: {
	boxId: string;
	at: Point;
	size: MapSize;
	allowed: boolean;
	label: string;
	onDrop: (boxId: string) => void;
}) {
	const className = "absolute z-10 truncate rounded-control border border-dashed bg-panel px-2 text-[11.5px]";
	const style = { left: at.x, top: at.y + size.height + 3, width: size.width, height: HEIGHT };
	if (!allowed)
		return (
			<div
				data-dock={boxId}
				title={label}
				className={cn(className, "border-line2 leading-[22px] text-fg3")}
				style={style}
			>
				{label}
			</div>
		);
	return (
		<button
			type="button"
			data-dock={boxId}
			title={label}
			className={cn(
				className,
				"border-brand text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring",
			)}
			style={style}
			onClick={() => {
				onDrop(boxId);
			}}
		>
			{label}
		</button>
	);
}
