import { useState } from "react";

import { Checkbox } from "@/components/design/Checkbox";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { InlineCode } from "@/components/design/InlineCode";

import { runRegions } from "./runs";

/** Asks before a run starts outside the schedule; a job in several regions offers the regions to run in. */
export function RunNowDialog({
	name,
	regions,
	pending,
	onConfirm,
	onClose,
}: {
	name: string;
	regions: readonly string[];
	pending: boolean;
	/** The regions to run in; undefined for every region the job runs in. */
	onConfirm: (regions: readonly string[] | undefined) => void;
	onClose: () => void;
}) {
	const [selected, setSelected] = useState<readonly string[]>(regions);
	const several = regions.length > 1;
	return (
		<ConfirmDialog
			open
			title={
				<>
					Run <InlineCode>{name}</InlineCode> now?
				</>
			}
			description="This starts one run of the deployed version outside the schedule."
			confirmLabel="Run now"
			confirmVariant="default"
			pendingLabel="Starting"
			pending={pending}
			onConfirm={() => {
				onConfirm(runRegions(selected, regions));
			}}
			onClose={onClose}
			confirmDisabled={selected.length === 0}
		>
			{several ? (
				<fieldset className="m-0 flex min-w-0 flex-col gap-2 border-0 p-0">
					<legend className="mb-1 text-[13px] text-fg3">Runs once in each selected region</legend>
					{regions.map((region) => (
						<label key={region} className="flex items-center gap-2.5 text-[13px]">
							<Checkbox
								checked={selected.includes(region)}
								onCheckedChange={(on) => {
									setSelected(on ? [...selected, region] : selected.filter((r) => r !== region));
								}}
							/>
							<span className="font-mono text-[12.5px]">{region}</span>
						</label>
					))}
				</fieldset>
			) : (
				<span className="text-[13px] text-fg3">
					Runs in <span className="font-mono">{regions[0] ?? "its region"}</span>
				</span>
			)}
		</ConfirmDialog>
	);
}
