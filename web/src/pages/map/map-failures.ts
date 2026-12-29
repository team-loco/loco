import type { FailedRead } from "@/components/design/FailedReads";

import type { LineKind } from "@/lib/routes";
import type { Traffic } from "./useTraffic";

interface Read {
	error: unknown;
	retry: () => Promise<unknown>;
}

/** The reads a map draws without when they fail: the layout and job runs always, the lines of the kind shown. */
export function mapFailures({
	kind,
	layout,
	jobRuns,
	references,
	traffic,
	trafficLines,
}: {
	kind: LineKind;
	layout: Read;
	jobRuns: Read;
	references: Read;
	traffic: Traffic | undefined;
	trafficLines: Read;
}): FailedRead[] {
	const reads: FailedRead[] = [
		{ what: "the saved layout", ...layout },
		{ what: "job runs", ...jobRuns },
	];
	if (kind === "variables") return [...reads, { what: "the lines", ...references }];
	return [
		...reads,
		{ what: "the traffic lines", ...trafficLines },
		{
			what: "the calls from the internet",
			error: (traffic?.state === "read" ? traffic.internetError : undefined) ?? null,
			retry: trafficLines.retry,
		},
	];
}
