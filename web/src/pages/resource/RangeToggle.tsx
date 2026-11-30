import { useOrgWorkspace } from "@/context/ContextProvider";
import { useTelemetryMaxRange } from "@/hooks/useObservabilityMaxRange";
import { rangesWithin } from "@/lib/obs-time";
import { SoonTag } from "@/components/design/SoonTag";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";

import { METRIC_RANGES, type MetricRange } from "./metric";

const UNSUPPORTED_RANGE = "7d";

export function RangeToggle({ range, onRange }: { range: MetricRange; onRange: (range: MetricRange) => void }) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const maximum = useTelemetryMaxRange("metricDays", activeOrgId ?? "", activeWorkspaceId ?? "");
	const ranges = rangesWithin([...METRIC_RANGES, UNSUPPORTED_RANGE], maximum ?? 0);
	return (
		<ToggleGroup
			variant="segmented"
			aria-label="Time range"
			value={[range]}
			onValueChange={(v: string[]) => {
				const next = METRIC_RANGES.find((r) => r === v[0]);
				if (next !== undefined) onRange(next);
			}}
		>
			{ranges
				.filter((r) => r !== UNSUPPORTED_RANGE)
				.map((r) => (
					<ToggleGroupItem key={r} value={r}>
						{r}
					</ToggleGroupItem>
				))}
			{ranges.includes(UNSUPPORTED_RANGE) && (
				<ToggleGroupItem value={UNSUPPORTED_RANGE} disabled>
					{UNSUPPORTED_RANGE}
					<SoonTag />
				</ToggleGroupItem>
			)}
		</ToggleGroup>
	);
}
