import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { useEffect, useRef, useState } from "react";

import type { HeldVolume, Writes } from "./dock";
import { detachVerdict, verdict } from "./dock";
import type { MapNode } from "./graph";
import type { Grab } from "./useDragPan";

/** What the shelf answers to as a drop target. */
export const SHELF = "shelf";

/** A drop waiting to be confirmed. */
export interface Drop {
	kind: "attach" | "detach";
	resource: Resource;
	volume: Resource;
}

/** The target an element belongs to: a box's ID, or the shelf. */
function targetAt(element: Element | null): string | undefined {
	const target = element?.closest("[data-box],[data-dock],[data-shelf]");
	if (!target) return undefined;
	if (target.hasAttribute("data-shelf")) return SHELF;
	return target.getAttribute("data-box") ?? target.getAttribute("data-dock") ?? undefined;
}

/**
 * Picking up a volume and putting it down: by dragging it, or by clicking it and then a socket. A drop only asks
 * for confirmation.
 */
export function useDock(
	nodes: readonly MapNode[],
	volumes: readonly Resource[],
	environmentId: string,
	writes: Writes,
) {
	const [picked, setPicked] = useState<string | null>(null);
	const [pointer, setPointer] = useState<{ x: number; y: number } | null>(null);
	const [drop, setDrop] = useState<Drop | null>(null);
	const heldOf = (volumeId: string): HeldVolume | undefined => {
		const volume = volumes.find((one) => one.id === volumeId);
		if (volume === undefined) return undefined;
		return { volume, holder: nodes.find((node) => node.volume?.volumeId === volumeId) };
	};
	const held = picked === null ? undefined : heldOf(picked);
	// The volume a pointer is dragging; Escape takes it away before the release.
	const draggedRef = useRef<string | null>(null);
	/** Puts the volume on a target; one that refuses it leaves it picked up, with the reasons in sight. */
	const put = (volumeId: string, target: string) => {
		const taken = heldOf(volumeId);
		if (taken === undefined) return;
		const { holder, volume } = taken;
		if (target === SHELF) {
			if (holder === undefined) setPicked(null);
			if (holder === undefined || !detachVerdict(holder, writes).allowed) return;
			setDrop({ kind: "detach", resource: holder.resource, volume });
		} else {
			const node = nodes.find((one) => one.id === target);
			if (node === undefined || verdict(node, taken, environmentId, writes)?.allowed !== true) return;
			setDrop({ kind: "attach", resource: node.resource, volume });
		}
		setPicked(null);
		setPointer(null);
	};
	useEffect(() => {
		if (picked === null) return;
		const listening = new AbortController();
		window.addEventListener(
			"keydown",
			(event) => {
				if (event.key !== "Escape") return;
				draggedRef.current = null;
				setPicked(null);
				setPointer(null);
			},
			{ signal: listening.signal },
		);
		return () => {
			listening.abort();
		};
	}, [picked]);

	const grab: Grab = (target, press) => {
		const volumeId = target.closest("[data-volume]")?.getAttribute("data-volume");
		if (!volumeId) return undefined;
		let last = { x: press.clientX, y: press.clientY };
		draggedRef.current = volumeId;
		setPicked(volumeId);
		setPointer(last);
		return {
			move: ({ clientX, clientY }) => {
				last = { x: clientX, y: clientY };
				setPointer(last);
			},
			end: (kept) => {
				const live = kept && draggedRef.current === volumeId;
				const over = live ? targetAt(document.elementFromPoint(last.x, last.y)) : undefined;
				draggedRef.current = null;
				setPointer(null);
				if (over === undefined) setPicked(null);
				else put(volumeId, over);
			},
		};
	};

	return {
		held,
		/** Where a dragged volume is drawn; null while nothing is dragged. */
		pointer,
		drop,
		grab,
		pickUp: (volumeId: string) => {
			setPointer(null);
			setPicked((current) => (current === volumeId ? null : volumeId));
		},
		put: (target: string) => {
			if (picked !== null) put(picked, target);
		},
		close: () => {
			setDrop(null);
		},
	};
}
