import { Page, Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";

const HISTORY_ROWS = 5;

function Chart() {
	return (
		<div className="flex min-w-0 flex-col gap-2.5">
			<Skeleton className="h-5 w-32" />
			<Skeleton className="h-5 w-24" />
			<Skeleton className="h-[170px] w-full" />
		</div>
	);
}

/** The resource page's header, metrics and history, each the size of the loaded section it stands for. */
export function ResourceSkeleton() {
	return (
		<Page className="gap-5">
			<span role="status" className="sr-only">
				Loading resource
			</span>
			<div aria-hidden className="reveal-late flex flex-col gap-5">
				<div className="flex flex-wrap items-start justify-between gap-4">
					<div className="flex min-w-0 grow basis-64 flex-col gap-2">
						<div className="flex flex-wrap items-center gap-3">
							<Skeleton className="h-8 w-40" />
							<Skeleton className="h-6 w-20" />
						</div>
					</div>
					<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
						<Skeleton className="h-8 w-28" />
						<Skeleton className="h-8 w-24" />
						<Skeleton className="h-[30px] w-36" />
						<Skeleton className="size-8" />
					</div>
				</div>
				<Section
					title="Metrics"
					bodyClassName="flex flex-col gap-3 px-4 py-3"
					actions={<Skeleton className="h-8.5 w-44" />}
				>
					<div className="grid grid-cols-[repeat(auto-fit,minmax(min(320px,100%),1fr))] gap-7">
						<Chart />
						<Chart />
					</div>
					<div className="border-t border-line2 pt-3.5">
						<Skeleton className="h-5 w-64" />
					</div>
				</Section>
				<div className="flex min-w-0 flex-col gap-2.5">
					<Skeleton className="h-8 w-52" />
					<div className="flex min-w-0 flex-col rounded-card bg-panel pt-1.5">
						<Skeleton className="mx-5 my-3 h-4 w-48" />
						{Array.from({ length: HISTORY_ROWS }, (_, i) => (
							<Skeleton key={i} className="mx-5 my-4 h-4" />
						))}
					</div>
				</div>
			</div>
		</Page>
	);
}
