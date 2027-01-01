import { expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import { ListServiceMapBoxesResponseSchema, ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";

import {
	changesFrom,
	INTERNET,
	positionsOf,
	readBoxes,
	toSend,
	withChanges,
	withSent,
	withoutPositions,
	writeBoxes,
	type Box,
} from "./boxes";

const { API, SERVICE, WEB } = ServiceMapIcon;

test("a change keeps what it leaves out", () => {
	const saved = new Map([["a", { position: { x: 1, y: 2 }, icon: WEB }]]);
	expect(withChanges(saved, new Map([["a", { icon: API }]])).get("a")).toEqual({ position: { x: 1, y: 2 }, icon: API });
	expect(withChanges(saved, new Map([["b", { position: { x: 0, y: 0 } }]])).size).toBe(2);
});

test("only what differs from the saved boxes is a change", () => {
	const saved = new Map([["a", { position: { x: 1, y: 2 }, icon: WEB }]]);
	const draft = new Map([
		["a", { position: { x: 1, y: 2 }, icon: API }],
		["b", { icon: SERVICE }],
		["c", { position: { x: 0, y: 0 } }],
	]);
	expect(changesFrom(saved, draft)).toEqual(
		new Map<string, Box>([
			["a", { icon: API }],
			["c", { position: { x: 0, y: 0 } }],
		]),
	);
});

const places = new Map([
	["a", { x: 0, y: 0 }],
	["b", { x: 300, y: 0 }],
	["c", { x: 600, y: 0 }],
]);

test("a save with a move carries the place of every box that has none", () => {
	const saved = new Map([
		["a", { position: { x: 0, y: 0 } }],
		["b", { icon: WEB }],
	]);
	const sent = toSend(saved, new Map([["a", { position: { x: 5, y: 5 }, icon: API }]]), places);
	expect(sent.boxes).toEqual(
		new Map<string, Box>([
			["a", { position: { x: 5, y: 5 }, icon: API }],
			["b", { position: { x: 300, y: 0 } }],
			["c", { position: { x: 600, y: 0 } }],
		]),
	);
	expect(sent.unplaced).toEqual(["b", "c"]);
});

test("a save of icons alone carries no places", () => {
	const changes = new Map([["a", { icon: API }]]);
	expect(toSend(new Map(), changes, places)).toEqual({ boxes: changes, unplaced: [] });
});

test("after a save, a box nobody moved keeps the place it was given meanwhile", () => {
	const sent = toSend(new Map(), new Map([["a", { position: { x: 5, y: 5 } }]]), places);
	const boxes = withSent(new Map([["b", { position: { x: 9, y: 9 } }]]), sent);
	expect(boxes.get("a")).toEqual({ position: { x: 5, y: 5 } });
	expect(boxes.get("b")).toEqual({ position: { x: 9, y: 9 } });
	expect(boxes.get("c")).toEqual({ position: { x: 600, y: 0 } });
});

test("only the boxes on a map give it positions", () => {
	const boxes = new Map([
		["a", { position: { x: 1, y: 2 } }],
		["b", { icon: WEB }],
		["gone", { position: { x: 3, y: 4 } }],
	]);
	expect(positionsOf(boxes, ["a", "b"])).toEqual(new Map([["a", { x: 1, y: 2 }]]));
});

test("dropping positions keeps icons", () => {
	const boxes = new Map([
		["a", { position: { x: 1, y: 2 }, icon: WEB }],
		["b", { position: { x: 1, y: 2 } }],
	]);
	expect(withoutPositions(boxes)).toEqual(new Map([["a", { icon: WEB }]]));
});

test("the Internet's place is read and written apart from the resources' boxes", () => {
	const boxes = new Map<string, Box>([
		["a", { position: { x: 1, y: 2 }, icon: WEB }],
		["b", { icon: API }],
		[INTERNET, { position: { x: 0, y: -4 } }],
	]);
	const written = writeBoxes(boxes);
	expect(written.boxes.map(({ resourceId }) => resourceId)).toEqual(["a", "b"]);
	expect(readBoxes(create(ListServiceMapBoxesResponseSchema, written))).toEqual(boxes);
	expect(readBoxes(create(ListServiceMapBoxesResponseSchema, {})).size).toBe(0);
});
