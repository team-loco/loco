import { expect, test } from "bun:test";

import { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";

import { changesFrom, positionsOf, withChanges, withoutPositions } from "./boxes";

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
		new Map<string, object>([
			["a", { icon: API }],
			["c", { position: { x: 0, y: 0 } }],
		]) as never,
	);
});

test("only the boxes on a map give it positions", () => {
	const boxes = new Map([
		["a", { position: { x: 1, y: 2 } }],
		["b", { icon: WEB }],
		["gone", { position: { x: 3, y: 4 } }],
	]);
	expect(positionsOf(boxes, [{ id: "a" }, { id: "b" }])).toEqual(new Map([["a", { x: 1, y: 2 }]]));
});

test("dropping positions keeps icons", () => {
	const boxes = new Map([
		["a", { position: { x: 1, y: 2 }, icon: WEB }],
		["b", { position: { x: 1, y: 2 } }],
	]);
	expect(withoutPositions(boxes)).toEqual(new Map([["a", { icon: WEB }]]));
});
