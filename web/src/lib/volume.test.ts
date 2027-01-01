import { describe, expect, test } from "bun:test";

import { mountPathError, mountUserError, sizeError } from "./volume";

describe("sizeError", () => {
	test("takes a whole number of GiB", () => {
		expect(sizeError("10")).toBeNull();
		for (const text of ["", "0", "1.5", "-1", "10Gi", "2147483648"]) expect(sizeError(text)).not.toBeNull();
	});

	test("refuses a size below the volume's", () => {
		expect(sizeError("10", 10)).toBeNull();
		expect(sizeError("9", 10)).toBe("A volume only grows. Enter at least 10 GiB.");
	});
});

test("mountPathError takes only an absolute folder below /", () => {
	expect(mountPathError("/var/lib/postgresql")).toBeNull();
	expect(mountPathError("/data/.cache")).toBeNull();
	for (const path of ["", "/", "data", "/data/", "/a//b", "/a/../b", "/a/.", "/a:b"])
		expect(mountPathError(path)).not.toBeNull();
});

test("mountUserError takes an empty user or a number up to 65535", () => {
	for (const text of ["", "999", "65535"]) expect(mountUserError(text)).toBeNull();
	for (const text of ["0", "65536", "root", "1.5"]) expect(mountUserError(text)).not.toBeNull();
});
