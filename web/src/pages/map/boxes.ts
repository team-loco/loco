import { ServiceMapIcon, type ServiceMapBox } from "@gen/loco/environment/v1/environment_pb";

import type { Point } from "./geometry";

/** What people set for a box; what they left out is worked out by the map. */
export interface Box {
	position?: Point;
	icon?: ServiceMapIcon;
}

/** Boxes under their resource's ID. */
export type Boxes = ReadonlyMap<string, Box>;

export const NO_BOXES: Boxes = new Map();

export function readBoxes(boxes: readonly ServiceMapBox[]): Boxes {
	return new Map(
		boxes.map(({ resourceId, position, icon }) => [
			resourceId,
			{
				...(position !== undefined && { position: { x: position.x, y: position.y } }),
				...(icon !== ServiceMapIcon.UNSPECIFIED && { icon }),
			},
		]),
	);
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

/** The positions of the boxes that are on a map. */
export function positionsOf(boxes: Boxes, nodes: readonly { id: string }[]): Map<string, Point> {
	return new Map(
		nodes.flatMap(({ id }) => {
			const position = boxes.get(id)?.position;
			return position === undefined ? [] : [[id, position] as const];
		}),
	);
}
