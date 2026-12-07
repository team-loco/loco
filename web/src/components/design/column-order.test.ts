import { describe, expect, test } from "bun:test";
import { columnOrder, parseOrder } from "./column-order";

describe("columnOrder", () => {
	test("follows the stored order", () => {
		expect(columnOrder(["time", "level", "message"], ["message", "time", "level"])).toEqual([
			"message",
			"time",
			"level",
		]);
	});

	test("places a column missing from the stored order after the column before it", () => {
		expect(columnOrder(["time", "level", "region", "message"], ["message", "time", "level"])).toEqual([
			"message",
			"time",
			"level",
			"region",
		]);
		expect(columnOrder(["time", "level", "message"], ["level", "message"])).toEqual(["time", "level", "message"]);
	});

	test("drops stored columns the table no longer has", () => {
		expect(columnOrder(["time", "message"], ["region", "message", "time"])).toEqual(["message", "time"]);
	});
});

test("parseOrder keeps only column ids", () => {
	expect(parseOrder(["time", 3, null, "message"])).toEqual(["time", "message"]);
	expect(parseOrder({ time: 1 })).toEqual([]);
});
