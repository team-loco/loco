import type { ReactNode } from "react";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { useWidth } from "@/hooks/useWidth";
import { Switcher } from "@/pages/resource/ResourceHeader";

/** The head of a bucket's or volume's page: its name, type, status and actions. */
export function StorageHeader({
	resource,
	environmentId,
	type,
	status,
	address,
	actions,
}: {
	resource: Resource;
	environmentId: string;
	type: { label: string; icon: ReactNode };
	status: ReactNode;
	address?: ReactNode;
	actions: ReactNode;
}) {
	const [titleWidth, measureTitle] = useWidth();
	return (
		<div className="flex flex-wrap items-start justify-between gap-4">
			<div className="flex min-w-0 grow basis-64 flex-col gap-2">
				<div className="flex flex-wrap items-center gap-3">
					<div className="flex items-center gap-1">
						<h1 ref={measureTitle} className="m-0 text-[28px] leading-[1.15] font-normal tracking-[-0.03em] break-all">
							{resource.name}
						</h1>
						<Switcher current={resource} environmentId={environmentId} offset={titleWidth + 4} />
					</div>
					<span
						data-slot="storage-type"
						className="inline-flex h-6 items-center gap-[5px] rounded-[5px] px-2 text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line2)] [&_svg]:size-3.5 [&_svg]:text-fg3"
					>
						{type.icon}
						{type.label}
					</span>
					{status}
				</div>
				{address}
				{(resource.description ?? "") !== "" && <p className="m-0 text-[13.5px] text-fg2">{resource.description}</p>}
			</div>
			<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">{actions}</div>
		</div>
	);
}
