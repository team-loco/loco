import { describe, expect, test } from "bun:test";

import { accessLabel, presetOf } from "./access";

describe("access label", () => {
	test("names the presets", () => {
		expect(accessLabel([])).toBe("None");
		expect(accessLabel(["read"])).toBe("Read");
		expect(accessLabel(["write", "read"])).toBe("Write");
		expect(accessLabel(["read", "write", "admin"])).toBe("Admin");
	});
	test("lists the exact scopes held when they are not a preset", () => {
		expect(accessLabel(["write"])).toBe("write only");
		expect(accessLabel(["admin"])).toBe("admin only");
		expect(accessLabel(["admin", "read"])).toBe("read, admin only");
		expect(presetOf(["write"])).toBeNull();
	});
});
