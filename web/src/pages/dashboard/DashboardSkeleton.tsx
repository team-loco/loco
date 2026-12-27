import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";

const ROWS = 4;

export function DashboardSkeleton({ title }: { title?: string }) {
	return (
		<Section title={title}>
			<div className="flex flex-col gap-2 p-4">
				{Array.from({ length: ROWS }, (_, i) => (
					<Skeleton key={i} className="h-9 w-full" />
				))}
			</div>
		</Section>
	);
}
