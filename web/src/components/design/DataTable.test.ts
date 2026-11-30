import { expect, test } from "bun:test";
import { gridTracks } from "./DataTable";

const columns = [
	{ id: "actor", columnDef: { minSize: 90, meta: { fit: true, fitMax: 220 } }, getSize: () => 220 },
	{ id: "image", columnDef: { minSize: 90, meta: { grow: true } }, getSize: () => 160 },
	{ id: "actions", columnDef: { meta: { pinEnd: true } }, getSize: () => 48 },
] as unknown as Parameters<typeof gridTracks>[0];

test("fit and grow tracks can shrink to their minimum beside sticky actions", () => {
	expect(gridTracks(columns, {})).toBe("minmax(90px,max-content) minmax(90px,1fr) max-content");
});

test("explicit column widths stay fixed while sticky actions take the remaining space", () => {
	expect(gridTracks(columns, { actor: 180, image: 200 })).toBe("180px 200px minmax(max-content,1fr)");
});
