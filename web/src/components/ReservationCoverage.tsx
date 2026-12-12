import type { AllocationCoverage } from "@gen/loco/capacity/v1/capacity_pb";

import { pluralize } from "@/lib/format";

export function ReservationCoverage({ coverage }: { coverage: AllocationCoverage | undefined }) {
	if (coverage === undefined || (coverage.missingClusters === 0 && coverage.staleClusters === 0)) return null;
	return (
		<div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-5 py-2 text-[12px] text-fg3">
			<span className="text-warn-fg">Partial reservations</span>
			{coverage.missingClusters > 0 && <span>{pluralize(coverage.missingClusters, "cluster")} not reporting</span>}
			{coverage.staleClusters > 0 && <span>{pluralize(coverage.staleClusters, "cluster")} stale</span>}
		</div>
	);
}
