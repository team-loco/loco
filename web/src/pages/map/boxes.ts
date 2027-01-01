import { ServiceMapIcon, type ListServiceMapBoxesResponse } from "@gen/loco/environment/v1/environment_pb";

import type { Point } from "./geometry";

/** The ID of the Internet's box, the end of a traffic line that is no resource. No resource has this ID. */
export const INTERNET = "internet";

/** What people set for a box; what they left out is worked out by the map. */
export interface Box {
	position?: Point;
	icon?: ServiceMapIcon;
}

/** Boxes under their resource's ID, and the Internet's under `INTERNET`. */
export type Boxes = ReadonlyMap<string, Box>;

export const NO_BOXES: Boxes = new Map();

export function readBoxes({ boxes, internet }: Pick<ListServiceMapBoxesResponse, "boxes" | "internet">): Boxes {
	const read = new Map<string, Box>(
		boxes.map(({ resourceId, position, icon }) => [
			resourceId,
			{
				...(position !== undefined && { position: { x: position.x, y: position.y } }),
				...(icon !== ServiceMapIcon.UNSPECIFIED && { icon }),
			},
		]),
	);
	if (internet !== undefined) read.set(INTERNET, { position: { x: internet.x, y: internet.y } });
	return read;
}

/** The boxes as the API holds them, the Internet's apart from the resources'. */
export function writeBoxes(boxes: Boxes) {
	const resources = [...boxes].filter(([id]) => id !== INTERNET);
	return {
		boxes: resources.map(([resourceId, box]) => ({ resourceId, ...box })),
		internet: boxes.get(INTERNET)?.position,
	};
}

/** The boxes with `changes` over them. */
export function withChanges(boxes: Boxes, changes: Boxes): Boxes {
	return new Map([...boxes, ...[...changes].map(([id, change]) => [id, { ...boxes.get(id), ...change }] as const)]);
}

export const samePlace = (a: Point | undefined, b: Point | undefined) => a?.x === b?.x && a?.y === b?.y;

/** A service with no icon picked has the service one. */
export const iconOf = (box: Box | undefined) => box?.icon ?? ServiceMapIcon.SERVICE;

/** The part of `changes` that differs from the boxes. */
export function changesFrom(boxes: Boxes, changes: Boxes): Boxes {
	return new Map(
		[...changes].flatMap(([id, { position, icon }]) => {
			const from = boxes.get(id);
			const change: Box = {
				...(position !== undefined && !samePlace(position, from?.position) && { position }),
				...(icon !== undefined && icon !== iconOf(from) && { icon }),
			};
			return Object.keys(change).length === 0 ? [] : [[id, change] as const];
		}),
	);
}

/** What a save sends: the changes and, once one of them is a move, the place of every box that has none saved. */
export interface Sent {
	boxes: Boxes;
	/** The boxes nobody moved. A place someone else gave one meanwhile stays. */
	unplaced: readonly string[];
}

/** The save for `changes` on a map showing its boxes at `places`. */
export function toSend(saved: Boxes, changes: Boxes, places: ReadonlyMap<string, Point>): Sent {
	const placed = (boxes: Boxes, id: string) => boxes.get(id)?.position !== undefined;
	const moves = [...changes.values()].some(({ position }) => position !== undefined);
	const rest = moves ? [...places].filter(([id]) => !placed(saved, id) && !placed(changes, id)) : [];
	const settled: Boxes = new Map(rest.map(([id, position]) => [id, { position }]));
	return { boxes: withChanges(settled, changes), unplaced: [...settled.keys()] };
}

/** The boxes after a save. */
export function withSent(boxes: Boxes, { boxes: sent, unplaced }: Sent): Boxes {
	const kept = new Map(
		unplaced.flatMap((id) => {
			const position = boxes.get(id)?.position;
			return position === undefined ? [] : [[id, { position }] as const];
		}),
	);
	return withChanges(withChanges(boxes, sent), kept);
}

/** The boxes with every position dropped, each going back to its automatic place. */
export function withoutPositions(boxes: Boxes): Boxes {
	return new Map([...boxes].flatMap(([id, { icon }]) => (icon === undefined ? [] : [[id, { icon }] as const])));
}

/** The positions of the boxes that are on a map, given their IDs. */
export function positionsOf(boxes: Boxes, ids: Iterable<string>): Map<string, Point> {
	return new Map(
		[...ids].flatMap((id) => {
			const position = boxes.get(id)?.position;
			return position === undefined ? [] : [[id, position] as const];
		}),
	);
}
