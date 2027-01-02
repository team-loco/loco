import { PlusIcon } from "lucide-react";
import { Link } from "react-router";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";

import { Button } from "@/components/design/Button";
import { PartialError } from "@/components/design/ErrorState";
import { Field, FieldError } from "@/components/design/Field";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SearchSelect } from "@/components/design/SearchSelect";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { resourcePath } from "@/lib/routes";
import { configuredVolume } from "@/lib/volume";
import { mountedEdit, type VolumeEdit } from "@/lib/volume-draft";

import { MountFields } from "./MountFields";
import { VolumeRegionCards, VolumeSizeInput } from "./VolumeFields";
import type { VolumeEditorState } from "./useVolumeEditor";
import { VolumeWarnings } from "./VolumeWarnings";

const SOURCES = [
	{ value: "existing", label: "Existing volume" },
	{ value: "new", label: "New volume" },
];

const REGION_LIST = new Intl.ListFormat("en-US");

const GRID = "grid max-w-[640px] grid-cols-1 items-start gap-x-4 gap-y-3.5 sm:grid-cols-2";

/** The volume of a service or job in one environment: the fields a save of the page's settings stores. */
export function VolumeEditor({
	resource,
	env,
	volume,
	canWrite,
	disabled,
	tried,
	refusedFolder,
	leftover,
	onEdit,
	onGrow,
	onRemove,
}: {
	resource: Resource;
	env: Environment;
	volume: VolumeEditorState;
	canWrite: boolean;
	/** A save is running, or the settings can't be edited. */
	disabled: boolean;
	/** Save was pressed, so every problem shows. */
	tried: boolean;
	/** Why the API refused the folder of the last save. */
	refusedFolder: { path: string; message: string } | null;
	/** The volume the last save created and could not attach. */
	leftover: string | null;
	onEdit: (edit: VolumeEdit | undefined) => void;
	onGrow: (size: string | undefined) => void;
	/** Detaches the volume or drops the one not saved yet, and any typed size with it. */
	onRemove: (edit: null | undefined) => void;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const { noun, mount, mounted, edit, source, keeps, values, problems } = volume;
	const managed = resource.partial !== undefined;
	const readOnly = managed || !canWrite;
	const locked = readOnly || disabled;

	if (!volume.configured)
		return <p className="m-0 text-[13px] text-fg3">{`Deploy the ${noun} in ${env.name} to attach a volume.`}</p>;

	const current: NonNullable<VolumeEdit> | undefined = edit ?? (mount === undefined ? undefined : mountedEdit(mount));
	const patch = (next: Partial<NonNullable<VolumeEdit>>) => {
		// The picked source stays: a volume the save creates would otherwise count as a free one.
		if (current !== undefined) onEdit({ ...current, source: current.source ?? source, ...next });
	};
	const shown = <P,>(problem: P, value: string) => (tried || value !== "" ? problem : null);
	const pathProblem = refusedFolder?.path === values.path ? refusedFolder.message : shown(problems.path, values.path);
	const restoring = volume.restoring && keeps;
	const attaching = edit ?? undefined;
	const replaced = keeps || attaching === undefined ? undefined : mounted;
	const regionProblem = tried && !volume.noCluster ? problems.region : null;

	const linkable = mounted !== undefined && activeOrgId !== null;
	const link =
		keeps && linkable ? (
			<Link
				to={resourcePath(activeOrgId, resource.workspaceId, mounted.id, { env: env.slug })}
				className="text-[13px] underline underline-offset-2"
			>
				Open volume
			</Link>
		) : null;

	const nameField = () => {
		if (keeps)
			return (
				<Field label="Name" hint={mountedHint()}>
					<Input
						value={mounted?.name ?? ""}
						placeholder={volume.mountedError === null ? "Loading" : "Unavailable"}
						disabled
					/>
				</Field>
			);
		if (source === "new")
			return (
				<Field label="Name" error={shown(problems.name, values.name)}>
					<Input
						value={values.name}
						autoComplete="off"
						disabled={locked}
						onChange={(e) => {
							patch({ name: e.target.value });
						}}
					/>
				</Field>
			);
		return (
			<Field label="Volume" error={tried ? problems.volume : null}>
				<SearchSelect
					options={volume.free.map((other) => ({
						value: other.id,
						label: other.name,
						detail: configuredVolume(other, env.id)?.region ?? "",
					}))}
					value={volume.volumeId}
					placeholder="Pick a volume"
					searchPlaceholder="Find a volume"
					empty="No volume is free."
					disabled={locked}
					onChange={(volumeId) => {
						patch({ volumeId });
					}}
				/>
			</Field>
		);
	};
	const mountedHint = () => {
		const region = mounted === undefined ? undefined : configuredVolume(mounted, env.id)?.region;
		return region === undefined ? undefined : (
			<>
				Stored in <span className="font-mono whitespace-nowrap">{region}</span>
			</>
		);
	};

	return (
		<div className="flex flex-col gap-4">
			{keeps && volume.mountedError !== null && (
				<PartialError title="Couldn’t load the volume" error={volume.mountedError} onRetry={volume.retryMounted} />
			)}
			{restoring && volume.failed === null && (
				<Notice>{`The volume's files are being restored. The ${noun} starts once they are there.`}</Notice>
			)}
			{restoring && volume.failed !== null && (
				<Notice tone="bad" detail={volume.failed.detail === "" ? undefined : volume.failed.detail}>
					{`Restoring the volume's files failed. The ${noun} can't start until they are there.`}
				</Notice>
			)}
			<VolumeWarnings resource={resource} environmentId={env.id} />
			{current === undefined || edit === null ? (
				<>
					<p className="m-0 text-[13px] text-fg3">
						{edit === null
							? `Saving detaches the volume. The ${noun} stops seeing its files, and a database starts empty. The volume and its data are kept.`
							: resource.type === ResourceType.JOB
								? "A run's files are lost when it ends. A volume is a disk that keeps one folder between runs."
								: "A container's files are lost on every deploy. A volume is a disk that keeps one folder."}
					</p>
					{!readOnly && (
						<div>
							<Button
								variant="outline"
								size="sm"
								disabled={locked}
								onClick={() => {
									onEdit({ path: "", user: "" });
								}}
							>
								<PlusIcon />
								Add volume
							</Button>
						</div>
					)}
				</>
			) : volume.loadError !== null ? (
				<PartialError title="Couldn’t load the volumes" error={volume.loadError} onRetry={volume.retryLoad} />
			) : volume.loading ? (
				<Skeleton role="status" aria-label="Loading volumes" className="h-20 w-full" />
			) : (
				<>
					{!keeps && volume.free.length > 0 && (
						<SegmentedChoice
							label="Volume to attach"
							options={SOURCES}
							value={source}
							disabled={locked}
							onChange={(next) => {
								patch({ source: next === "new" ? "new" : "existing" });
							}}
						/>
					)}
					<div className={GRID}>
						{nameField()}
						{(keeps || source === "new") && (
							<VolumeSizeInput
								value={values.size}
								region={volume.regions.find(
									(info) =>
										info.region ===
										(keeps && mounted !== undefined ? configuredVolume(mounted, env.id)?.region : values.region),
								)}
								currentSizeGib={keeps ? (volume.savedSize ?? 0) : 0}
								error={shown(problems.size, values.size)}
								disabled={locked}
								onChange={(size) => {
									if (keeps) onGrow(size === volume.savedSize?.toString() ? undefined : size);
									else patch({ size });
								}}
							/>
						)}
						<MountFields
							noun={resource.type === ResourceType.JOB ? "job" : "service"}
							path={values.path}
							user={values.user}
							pathError={pathProblem}
							userError={problems.user}
							disabled={locked}
							onChange={patch}
						/>
					</div>
					{!keeps && source === "new" && (
						<div className="flex max-w-[640px] flex-col gap-1.5">
							{volume.noCluster ? (
								<p className="m-0 text-[13px] text-fg3">{withCode`No cluster serves ${env.name} yet.`}</p>
							) : (
								<VolumeRegionCards
									regions={volume.regions}
									value={values.region}
									disabled={locked}
									onChange={(region) => {
										patch({ region });
									}}
								/>
							)}
							{regionProblem !== null && <FieldError>{regionProblem}</FieldError>}
						</div>
					)}
					{volume.regionsError !== null && source === "new" && (
						<PartialError title="Couldn’t load the regions" error={volume.regionsError} onRetry={volume.retryRegions} />
					)}
					{replaced !== undefined && (
						<p className="m-0 text-[13px] text-fg3">
							The files stay on <InlineCode>{replaced.name}</InlineCode>. Nothing is copied to the other volume.
						</p>
					)}
					{volume.leaves.length > 0 && (
						<p className="m-0 text-[13px] text-fg3">
							{`Saving stops the ${noun} in ${REGION_LIST.format(volume.leaves)}.`}
						</p>
					)}
					{leftover !== null && (
						<Notice tone="info">
							<InlineCode>{leftover}</InlineCode> was created and isn't attached. It's picked under Existing volume.
						</Notice>
					)}
					{!readOnly && (
						<div className="flex flex-wrap items-center gap-3">
							<Button
								variant="outline"
								size="sm"
								disabled={locked}
								onClick={() => {
									onRemove(mount === undefined ? undefined : null);
								}}
							>
								{keeps ? "Detach volume" : "Remove"}
							</Button>
							{keeps && <span className="text-[13px] text-fg3">Detaching keeps the volume and its data.</span>}
							{link}
						</div>
					)}
					{readOnly && link}
				</>
			)}
			{managed && (
				<p className="m-0 text-[13px] text-fg3">
					<InlineCode>loco.yaml</InlineCode> manages this {noun}. Change its volume in the file.
				</p>
			)}
		</div>
	);
}
