import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { UnitInput } from "@/components/design/UnitInput";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useOrgLimits } from "@/hooks/useOrgLimits";
import { largestVolumeGib, sizeLabel, volumeRegionNote } from "@/lib/volume";

/** The region of a new volume, as cards; a region that can't take one says why and can't be picked. */
export function VolumeRegionCards({
	regions,
	value,
	disabled = false,
	onChange,
}: {
	regions: readonly RegionInfo[];
	value: string;
	disabled?: boolean;
	onChange: (region: string) => void;
}) {
	const picked = regions.find((info) => info.region === value);
	return (
		<div className="flex flex-col gap-1.5">
			<RegionCards
				single
				aria-label="Region"
				value={value === "" ? [] : [value]}
				onValueChange={(next: string[]) => {
					const [chosen] = next;
					if (chosen !== undefined) onChange(chosen);
				}}
			>
				{regions.map((info) => {
					const name = info.region;
					const note = volumeRegionNote(info);
					return (
						<RegionCard
							key={name}
							name={name}
							value={name}
							aria-label={`Store in ${name}`}
							health={info}
							configured={name === value}
							note={note}
							noteTone="warn"
							disabled={disabled || note !== undefined}
						/>
					);
				})}
			</RegionCards>
			{picked && (
				<span className="text-[12.5px] text-fg3">
					{picked.volumeBackups
						? "This region backs up volumes once a day."
						: "This region makes no backups, so you have to back the data up yourself."}
				</span>
			)}
		</div>
	);
}

export function VolumeSizeInput({
	value,
	error,
	region,
	disabled = false,
	hideLabel = false,
	onChange,
}: {
	value: string;
	error: string | null | undefined;
	/** The chosen region, whose free room shows under the field. */
	region: RegionInfo | undefined;
	disabled?: boolean;
	hideLabel?: boolean;
	onChange: (value: string) => void;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const limit = useOrgLimits(activeOrgId ?? "")?.maxVolumeSizeGib;
	const room = largestVolumeGib(region);
	const limited = room !== undefined && limit !== undefined && limit < room;
	return (
		<div className="flex max-w-[240px] flex-col gap-1.5">
			<UnitInput
				label="Size"
				unit="GiB"
				value={value}
				error={error ?? undefined}
				locked={disabled}
				reserve={false}
				hideLabel={hideLabel}
				placeholder="10"
				onChange={onChange}
			/>
			{room !== undefined && (
				<span className="text-[12.5px] text-fg3">
					{limited ? "The largest volume your organization can have is" : "The largest volume with room here is"}{" "}
					<span className="whitespace-nowrap">{sizeLabel(limited ? limit : room)}</span>.
				</span>
			)}
		</div>
	);
}
