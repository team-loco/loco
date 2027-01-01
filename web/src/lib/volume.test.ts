import { describe, expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import { ResourceSpecSchema } from "@gen/loco/resource/v1/resource_pb";

import { fitsVolume, mountPathError, mountUserError, sizeError } from "./volume";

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

const DEFAULTS = { minReplicas: 1, maxReplicas: 2 };

interface Target {
	enabled: boolean;
	minReplicas?: number;
	maxReplicas?: number;
	scalers?: { enabled: boolean };
}

const service = (regions: Record<string, Target>) =>
	create(ResourceSpecSchema, { spec: { case: "service", value: { regions } } });
const one = { enabled: true, minReplicas: 1, maxReplicas: 1 };
const fits = (regions: Record<string, Target>, region = "west", defaults = DEFAULTS) =>
	fitsVolume(service(regions), region, defaults);

describe("fitsVolume", () => {
	test("takes one replica in the volume's region only", () => {
		expect(fits({ west: one, east: { ...one, enabled: false } })).toBeTrue();
		expect(fits({ west: one }, "east")).toBeFalse();
		expect(fits({ west: one, east: one })).toBeFalse();
		expect(fits({ west: { ...one, maxReplicas: 3 } })).toBeFalse();
	});

	test("takes scalers that are off, and refuses ones that are on", () => {
		expect(fits({ west: { ...one, scalers: { enabled: false } } })).toBeTrue();
		expect(fits({ west: { ...one, scalers: { enabled: true } } })).toBeFalse();
	});

	test("counts unset replicas as the API's defaults", () => {
		expect(fits({ west: { enabled: true } })).toBeFalse();
		expect(fits({ west: { enabled: true, maxReplicas: 1 } })).toBeTrue();
		expect(fits({ west: { enabled: true } }, "west", { minReplicas: 1, maxReplicas: 1 })).toBeTrue();
	});

	test("takes a stopped service or job, wherever the volume is", () => {
		expect(fits({ east: { ...one, enabled: false } })).toBeTrue();
		const job = create(ResourceSpecSchema, { spec: { case: "job", value: { regions: {} } } });
		expect(fitsVolume(job, "west", DEFAULTS)).toBeTrue();
	});
});
