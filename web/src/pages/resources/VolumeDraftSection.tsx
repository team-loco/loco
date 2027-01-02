import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";
import { PlusIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { FactChips } from "@/components/design/FactChips";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import type { PlanVolume } from "@/lib/deploy-plan";
import type { DraftVolume } from "@/lib/drafts";
import { defaultVolumeName, filledVolumeName, volumeNameError } from "@/lib/volume-draft";
import { slug } from "@/lib/slug";
import { mountPathError, mountUserError, sizeError, volumeFacts, volumeRegionNote } from "@/lib/volume";
import { MountFields } from "@/pages/volume/MountFields";
import { VolumeSizeInput } from "@/pages/volume/VolumeFields";

/** The volume a draft asks for: what its fields show, what is wrong with them and what the deploy mounts. */
export function useDraftVolume(
	workspaceId: string,
	noun: "service" | "job",
	owner: { name: string; slug: string },
	volume: DraftVolume | undefined,
	regionName: string | undefined,
	regions: readonly RegionInfo[],
) {
	const created = volume?.id !== undefined;
	const defaultName = defaultVolumeName(owner.slug);
	const taken = useTakenKeys(workspaceId, volume === undefined || created ? [] : [volume.name ?? defaultName]);
	if (volume === undefined) return undefined;
	const name = volume.name ?? (created ? defaultName : filledVolumeName(defaultName, taken));
	const { sizeGib = "", path = "", user = "" } = volume;
	const region = regions.find((info) => info.region === regionName);
	const elsewhere = volume.region !== undefined && volume.region !== regionName;
	const regionNote = created ? undefined : volumeRegionNote(region);
	// The deploy creates the volume first, which would take the name from the service or job.
	const ownerName = slug(name) === owner.slug || name.trim().toLowerCase() === owner.name.trim().toLowerCase();
	const nameProblem = ownerName ? `The ${noun} takes this name. Pick another.` : volumeNameError(name, taken);
	let regionProblem: string | null = null;
	if (regionNote !== undefined) regionProblem = `${regionName ?? ""}: ${regionNote}`;
	if (elsewhere) regionProblem = `${name} is in ${volume.region ?? ""}. Deploy there to use it.`;
	const problems = {
		name: created ? null : nameProblem,
		region: regionProblem,
		size: created ? null : sizeError(sizeGib),
		path: mountPathError(path),
		user: mountUserError(user),
	};
	const problem = Object.values(problems).find((message) => message !== null) ?? null;
	const plan = (planRegion: string): PlanVolume => ({
		id: volume.id,
		name: name.trim(),
		region: planRegion,
		sizeGib: Number(sizeGib),
		path,
		user,
	});
	return { value: volume, created, name, size: sizeGib, path, user, region, problems, problem, plan };
}

/** The Volume section of a service or job drawer, closed until it is wanted. */
export function VolumeDraftSection({
	noun,
	volume,
	open,
	tried,
	onOpenChange,
	onChange,
}: {
	noun: "service" | "job";
	volume: ReturnType<typeof useDraftVolume>;
	open: boolean;
	/** Deploy was pressed, so every problem shows. */
	tried: boolean;
	onOpenChange: (open: boolean) => void;
	onChange: (volume: DraftVolume | undefined) => void;
}) {
	const summary =
		volume === undefined ? (
			"None"
		) : (
			<FactChips facts={volumeFacts({ name: volume.name, sizeGib: volume.size, path: volume.path })} />
		);
	const shown = <P,>(problem: P, value: string) => (tried || value !== "" ? problem : null);
	return (
		<CollapsibleRow title="Volume" summary={summary} open={open} onOpenChange={onOpenChange}>
			{volume === undefined ? (
				<>
					<span className="text-[12.5px] text-fg3">
						A container's files are lost on every deploy. A volume is a disk that keeps one folder.
					</span>
					<Button
						type="button"
						variant="outline"
						size="sm"
						className="self-start"
						onClick={() => {
							onChange({});
						}}
					>
						<PlusIcon />
						Add volume
					</Button>
				</>
			) : (
				<>
					<div className="grid grid-cols-1 items-start gap-x-4 gap-y-3.5 sm:grid-cols-2">
						<Field label="Name" error={shown(volume.problems.name, volume.name)}>
							<Input
								value={volume.name}
								autoComplete="off"
								disabled={volume.created}
								onChange={(e) => {
									onChange({ ...volume.value, name: e.target.value });
								}}
							/>
						</Field>
						<VolumeSizeInput
							value={volume.size}
							region={volume.region}
							disabled={volume.created}
							error={shown(volume.problems.size, volume.size)}
							onChange={(sizeGib) => {
								onChange({ ...volume.value, sizeGib });
							}}
						/>
						<MountFields
							noun={noun}
							path={volume.path}
							user={volume.user}
							pathError={shown(volume.problems.path, volume.path)}
							userError={volume.problems.user}
							onChange={(next) => {
								onChange({ ...volume.value, ...next });
							}}
						/>
					</div>
					{volume.problems.region !== null && (
						<span className="text-[12.5px] text-bad-fg">{volume.problems.region}</span>
					)}
					{volume.created && (
						<span className="text-[12.5px] text-fg3">
							<InlineCode>{volume.name}</InlineCode> is created. It stays if you discard this draft.
						</span>
					)}
					<span className="text-[12.5px] text-fg3">
						{noun === "job"
							? "With a volume, this job runs in one region."
							: "With a volume, this service runs one replica in one region, and is down briefly on each deploy."}
					</span>
					<Button
						type="button"
						variant="outline"
						size="sm"
						className="self-start"
						onClick={() => {
							onChange(undefined);
						}}
					>
						Remove
					</Button>
				</>
			)}
		</CollapsibleRow>
	);
}
