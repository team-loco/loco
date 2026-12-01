import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterCapacitySchema } from "@gen/loco/cluster/v1/cluster_pb";

import { headroom, reservations } from "./capacity-model";

const capacity = () =>
	create(ClusterCapacitySchema, {
		cpuMillicoresAllocatable: 8000n,
		cpuMillicoresRequested: 3500n,
		memoryBytesAllocatable: 16n * 1024n ** 3n,
		memoryBytesRequested: 6n * 1024n ** 3n,
		podsAllocatable: 220,
		podsAssigned: 42,
		podsRunning: 40,
		reportedAt: timestampFromMs(1000),
	});

describe("deployment headroom", () => {
	test("separates requested CPU/memory and assigned pod slots from measured usage", () => {
		const rows = reservations(capacity());
		expect(rows.map(headroom)).toEqual(["4.5 vCPU unreserved", "10 GiB unreserved", "178 unreserved"]);
		expect(rows[2]?.requested).toBe(42);
	});

	test("reports oversubscription instead of hiding it as zero free", () => {
		const report = capacity();
		report.cpuMillicoresRequested = 9000n;
		expect(headroom(reservations(report)[0]!)).toBe("1 vCPU over capacity");
	});
});
