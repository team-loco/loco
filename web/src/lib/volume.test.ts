import { describe, expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import {
	ListVolumeBackupsResponseSchema,
	RegionAvailability,
	RegionInfoSchema,
	ResourceSpecSchema,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";

import {
	fitsVolume,
	mayHaveBackups,
	mountPathError,
	mountUserError,
	restoreSizeError,
	sizeError,
	suggestedVolumeRegion,
	volumeFreeSteps,
} from "./volume";

describe("sizeError", () => {
	test("takes a whole number of GiB", () => {
		expect(sizeError("10")).toBeNull();
		for (const text of ["", "0", "1.5", "-1", "10Gi", "2147483648"]) expect(sizeError(text)).not.toBeNull();
	});

	test("refuses a size below the smallest allowed", () => {
		expect(sizeError("10", 10)).toBeNull();
		expect(sizeError("9", 10)).toBe("A disk never shrinks. Enter at least 10 GiB.");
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

describe("suggestedVolumeRegion", () => {
	const regions = [
		create(RegionInfoSchema, { region: "us-ca-1", volumes: true }),
		create(RegionInfoSchema, { region: "us-va-1", volumes: false }),
		create(RegionInfoSchema, { region: "ap-1", volumes: true, availability: RegionAvailability.OFFLINE }),
	];

	test("suggests a listed region that takes volumes, and no other", () => {
		expect(suggestedVolumeRegion(regions, "us-ca-1")).toBe("us-ca-1");
		expect(suggestedVolumeRegion(regions, "us-va-1")).toBe("");
		expect(suggestedVolumeRegion(regions, "eu-west-1")).toBe("");
		expect(suggestedVolumeRegion(regions, "ap-1")).toBe("");
		expect(suggestedVolumeRegion([], "us-ca-1")).toBe("");
	});
});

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

test("a restored volume is at least as large as the one its backup is of", () => {
	expect(restoreSizeError("10", 10)).toBeNull();
	expect(restoreSizeError("20", 10)).toBeNull();
	expect(restoreSizeError("9", 10)).toBe("Enter at least 10 GiB, the size of the volume this backup came from.");
	expect(restoreSizeError("ten", 10)).toBe("Enter a whole number of GiB.");
});

test("a volume may have backups until its region says it has none", () => {
	const report = (backups?: { runningSince?: { seconds: bigint } }) =>
		create(ListVolumeBackupsResponseSchema, backups === undefined ? {} : { backups });
	expect(mayHaveBackups(undefined)).toBe(true);
	expect(mayHaveBackups(report())).toBe(true);
	expect(mayHaveBackups(report({}))).toBe(false);
	expect(mayHaveBackups(report({ runningSince: { seconds: 1n } }))).toBe(true);
	const heard = { regionReportedAt: { seconds: 1n } };
	expect(mayHaveBackups(create(ListVolumeBackupsResponseSchema, heard))).toBe(false);
	expect(mayHaveBackups(create(ListVolumeBackupsResponseSchema, { ...heard, enabled: true }))).toBe(true);
});

test("a held volume names the steps that fit its user", () => {
	expect(volumeFreeSteps(ResourceType.SERVICE)).toBe(
		"deploy a version that starts successfully, or delete the service",
	);
	expect(volumeFreeSteps(ResourceType.JOB)).toBe("cancel the job's run, or delete the job");
});
