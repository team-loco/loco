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

const samePlace = (a: Point | undefined, b: Point | undefined) => a?.x === b?.x && a?.y === b?.y;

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
