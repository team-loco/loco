import { expect, test } from "bun:test";

import { assignSlots } from "./series-color";

const names = (count: number) => Array.from({ length: count }, (_, i) => `/p${String(i)}`);

test("the first batch of names gets different slots", () => {
	const slots = assignSlots(new Map(), names(8));
	expect(new Set(slots.values()).size).toBe(8);
});

test("adding a name never moves the names already there", () => {
	const before = assignSlots(new Map(), ["/b", "/d"]);
	const after = assignSlots(before, ["/a", "/b", "/c", "/d"]);
	expect(after.get("/b")).toBe(before.get("/b"));
	expect(after.get("/d")).toBe(before.get("/d"));
	expect(new Set(after.values()).size).toBe(4);
});

test("a name that leaves and returns gets its old slot", () => {
	const first = assignSlots(new Map(), ["/a", "/b"]);
	const without = assignSlots(first, ["/b", "/c"]);
	expect(assignSlots(without, ["/a", "/b", "/c"]).get("/a")).toBe(first.get("/a"));
});

test("more names than slots repeat slots", () => {
	const slots = assignSlots(new Map(), names(10));
	expect(slots.size).toBe(10);
	expect(new Set(slots.values()).size).toBe(8);
});
