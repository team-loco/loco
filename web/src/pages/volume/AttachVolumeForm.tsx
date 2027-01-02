import { useQuery as useTanstackQuery } from "@tanstack/react-query";
import { useQuery } from "@connectrpc/connect-query";
import { useState } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { PartialError } from "@/components/design/ErrorState";
import { Field, FieldError } from "@/components/design/Field";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SearchSelect } from "@/components/design/SearchSelect";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { Skeleton } from "@/components/design/Skeleton";
import { useHeldRead } from "@/hooks/useHeldError";
import { useStorageCreate } from "@/hooks/useStorageCreate";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { useWorkspaceResourcesOptions } from "@/hooks/workspace-resources";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { derivedSlugError, nameError } from "@/lib/slug";
import {
	configuredVolume,
	DEPLOY_OUTAGE,
	fitsVolume,
	mountedVolume,
	mountPathError,
	mountUserError,
	sizeError,
	USER_HINT,
	suggestedVolumeRegion,
	volumeState,
} from "@/lib/volume";

import type { Attachment, useAttachVolume } from "./useAttachVolume";
import { VolumeRegionCards, VolumeSizeInput } from "./VolumeFields";

const SOURCES = [
	{ value: "existing", label: "Existing volume" },
	{ value: "new", label: "New volume" },
];

const REGION_LIST = new Intl.ListFormat("en-US");

interface MountForm {
	source: string;
	volumeId: string;
	name: string;
	size: string;
	region: string;
	path: string;
	user: string;
}

/** What the folder is, and where the database images keep their data. */
function FolderHint({ noun }: { noun: string }) {
	return (
		<>
			<span className="block">Where the {noun} sees the volume's files.</span>
			<span className="block">
				Postgres 18 and newer: <InlineCode>/var/lib/postgresql</InlineCode>
			</span>
			<span className="block">
				Postgres 17 and older: <InlineCode>/var/lib/postgresql/data</InlineCode>, with the variable{" "}
				<InlineCode>PGDATA</InlineCode> set to <InlineCode>/var/lib/postgresql/data/pgdata</InlineCode>
			</span>
			<span className="block">
				MongoDB: <InlineCode>/data/db</InlineCode>
			</span>
		</>
	);
}

/** Picks or creates a volume, and the folder and user the service or job sees it as. */
export function AttachVolumeForm({
	resource,
	env,
	attach,
	disabled,
	discards,
	onAttached,
	onDone,
}: {
	resource: Resource;
	env: Environment;
	attach: ReturnType<typeof useAttachVolume>;
	/** The page is saving its other settings. */
	disabled: boolean;
	/** The page has unsaved edits that attaching drops. */
	discards: boolean;
	onAttached: () => void;
	/** Closes the form, after a save or a cancel. */
	onDone: () => void;
}) {
	const noun = resource.type === ResourceType.JOB ? "job" : "service";
	const list = useTanstackQuery(useWorkspaceResourcesOptions(resource.workspaceId, ResourceType.VOLUME));
	const listError = useHeldRead(list);
	const regionsQuery = useQuery(listRegions, { environmentId: env.id });
	const regionsError = useHeldRead(regionsQuery);
	const configQuery = useQuery(getConfig, {});
	const configError = useHeldRead(configQuery);
	const creation = useStorageCreate(resource.workspaceId, env);
	const mount = mountedVolume(resource, env.id);
	const configuration = resourceConfiguration(resource, env.id);
	const [tried, setTried] = useState(false);
	const [confirming, setConfirming] = useState(false);
	/** The volume this form created that the attach then left unattached. */
	const [leftover, setLeftover] = useState<string | null>(null);
	const [form, setForm] = useState<Partial<MountForm>>({});
	const defaultName = `${resource.slug}-volume`;
	const taken = useTakenKeys(resource.workspaceId, [form.name ?? defaultName], []);
	const defaultProblem = nameError(defaultName, taken.names) ?? derivedSlugError(defaultName, taken.slugs);
	const name = form.name ?? (defaultProblem === null ? defaultName : "");

	const loading = <Skeleton role="status" aria-label="Loading volumes" className="h-20 w-full" />;
	if (list.data === undefined)
		return listError === null ? (
			loading
		) : (
			<PartialError title="Couldn’t load the volumes" error={listError} onRetry={list.refetch} />
		);
	const defaults = configQuery.data?.serviceDefaults;
	if (defaults === undefined)
		return configError === null ? (
			loading
		) : (
			<PartialError title="Couldn’t load the settings" error={configError} onRetry={configQuery.refetch} />
		);

	const attached = list.data.resources.find((other) => other.id === mount?.volumeId);
	// A volume serves one service or job, and one being deleted takes none.
	const free = list.data.resources.filter((other) => {
		if (configuredVolume(other, env.id) === undefined) return false;
		const state = volumeState(other, env.id);
		const usedByOther = state?.usedBy !== undefined && state.usedBy.resourceId !== resource.id;
		return !usedByOther && state?.deleteAfter === undefined;
	});

	const source = form.source ?? (free.length === 0 ? "new" : "existing");
	const volumeId = form.volumeId ?? mount?.volumeId ?? "";
	const path = form.path ?? mount?.path ?? "";
	const user = form.user ?? mount?.user?.toString() ?? "";
	const size = form.size ?? "";
	const regions = regionsQuery.data?.regions ?? [];
	const runsIn = configuredRegions(resource, env.id);
	const onlyRegion = runsIn.length === 1 ? (runsIn[0] ?? "") : "";
	const newRegion = suggestedVolumeRegion(regions, form.region ?? onlyRegion);
	const picked = free.find((volume) => volume.id === volumeId);
	const targetRegion =
		source === "new" ? newRegion : picked === undefined ? "" : (configuredVolume(picked, env.id)?.region ?? "");
	const moves = targetRegion !== "" && !fitsVolume(configuration?.spec, targetRegion, defaults);
	const leaves = runsIn.filter((region) => region !== targetRegion);
	/** It runs in the volume's region only, so where it doesn't fit the volume the save changes just its replicas. */
	const staysPut = onlyRegion === targetRegion;
	const submitLabel = mount === undefined ? "Attach volume" : "Save volume";

	const noCluster = regionsQuery.data?.regions.length === 0;
	const nameProblem = nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs);
	const regionProblem = newRegion === "" ? "Pick a region." : null;
	const newProblem = nameProblem ?? sizeError(size) ?? regionProblem;
	const volumeProblem = source === "new" ? null : picked === undefined ? "Pick a volume." : null;
	const pathProblem = mountPathError(path);
	const userProblem = mountUserError(user);
	const problem = (source === "new" ? newProblem : volumeProblem) ?? pathProblem ?? userProblem;
	const busy = disabled || attach.pending || creation.isPending;
	const switches = source === "new" || (picked !== undefined && picked.id !== mount?.volumeId);
	/** The attached volume, once another is to take its place. */
	const replaced = switches ? attached : undefined;
	const refusedFolder = attach.refusedFolder?.path === path ? attach.refusedFolder.message : null;
	const shownPathProblem = tried || path !== "" ? pathProblem : null;

	const patch = (next: Partial<MountForm>) => {
		creation.clearError();
		setForm((current) => ({ ...current, ...next }));
	};

	const save = async () => {
		setConfirming(false);
		let id = volumeId;
		if (source === "new") {
			const created = await creation.create({
				name,
				description: "",
				spec: { case: "volume", value: { region: newRegion, sizeGib: Number(size) } },
			});
			if (created === undefined) return;
			id = created;
			// The volume exists from here on, so a failed attach leaves it picked.
			await list.refetch();
			patch({ source: "existing", volumeId: id });
		}
		const attachment: Attachment = {
			moveTo: moves ? targetRegion : undefined,
			mount: { volumeId: id, path, ...(user === "" ? {} : { user: BigInt(user) }) },
		};
		setLeftover(null);
		if (!(await attach.save(attachment))) {
			if (source === "new") setLeftover(name);
			return;
		}
		onAttached();
		onDone();
	};
	const submit = () => {
		setTried(true);
		if (problem !== null || busy) return;
		if (moves) setConfirming(true);
		else void save();
	};

	const error = creation.error ?? attach.error;
	return (
		<>
			<form
				noValidate
				aria-label="Attach a volume"
				className="flex max-w-[520px] flex-col gap-3.5"
				onSubmit={(e) => {
					e.preventDefault();
					submit();
				}}
			>
				<SegmentedChoice
					label="Volume to attach"
					options={SOURCES}
					value={source}
					disabled={busy}
					onChange={(next) => {
						patch({ source: next });
					}}
				/>
				{source === "existing" ? (
					<Field label="Volume" error={tried ? volumeProblem : null}>
						<SearchSelect
							options={free.map((volume) => ({
								value: volume.id,
								label: volume.name,
								detail: configuredVolume(volume, env.id)?.region ?? "",
							}))}
							value={volumeId}
							placeholder="Pick a volume"
							searchPlaceholder="Find a volume"
							empty="No volume is free."
							disabled={busy}
							onChange={(next) => {
								patch({ volumeId: next });
							}}
						/>
					</Field>
				) : (
					<>
						<Field label="Name" error={name !== "" || tried ? nameProblem : null}>
							<Input
								value={name}
								autoComplete="off"
								disabled={busy}
								onChange={(e) => {
									patch({ name: e.target.value });
								}}
							/>
						</Field>
						{noCluster ? (
							<p className="m-0 text-[13px] text-fg3">{withCode`No cluster serves ${env.name} yet.`}</p>
						) : (
							<VolumeRegionCards
								regions={regions}
								value={newRegion}
								disabled={busy}
								onChange={(region) => {
									patch({ region });
								}}
							/>
						)}
						{tried && !noCluster && regionProblem !== null && <FieldError>{regionProblem}</FieldError>}
						<VolumeSizeInput
							value={size}
							region={regions.find((info) => info.region === newRegion)}
							error={tried || size !== "" ? sizeError(size) : null}
							disabled={busy}
							onChange={(next) => {
								patch({ size: next });
							}}
						/>
					</>
				)}
				{replaced !== undefined && (
					<p className="m-0 text-[13px] text-fg3">
						The files stay on <InlineCode>{replaced.name}</InlineCode>. Nothing is copied to the other volume.
					</p>
				)}
				<Field label="Folder" hint={<FolderHint noun={noun} />} error={refusedFolder ?? shownPathProblem}>
					<Input
						value={path}
						className="font-mono"
						placeholder="/data"
						autoComplete="off"
						spellCheck={false}
						disabled={busy}
						onChange={(e) => {
							patch({ path: e.target.value });
						}}
					/>
				</Field>
				<Field label="Runs as user" hint={USER_HINT} error={userProblem}>
					<Input
						value={user}
						className="font-mono"
						inputMode="numeric"
						placeholder="The image's own"
						autoComplete="off"
						disabled={busy}
						onChange={(e) => {
							patch({ user: e.target.value });
						}}
					/>
				</Field>
				<p className="m-0 text-[13px] text-fg3">
					{resource.type === ResourceType.JOB
						? "A job with a volume runs in the volume's region only."
						: `With a volume attached the service runs as one replica in the volume's region, with no autoscaling. ${DEPLOY_OUTAGE}`}
				</p>
				{discards && (
					<Notice tone="info">
						{resource.type === ResourceType.JOB
							? "Saving this volume discards your unsaved region changes."
							: "Saving this volume discards your unsaved region and scaling changes."}
					</Notice>
				)}
				<div className="flex flex-wrap gap-2">
					<Button type="submit" size="sm" disabled={busy}>
						{submitLabel}
					</Button>
					<Button type="button" variant="outline" size="sm" disabled={busy} onClick={onDone}>
						Cancel
					</Button>
				</div>
			</form>
			{regionsError !== null && source === "new" && (
				<PartialError title="Couldn’t load the regions" error={regionsError} onRetry={regionsQuery.refetch} />
			)}
			{error !== null && <Notice tone="bad">{error}</Notice>}
			{leftover !== null && (
				<Notice tone="info">
					<InlineCode>{leftover}</InlineCode> was created and isn't attached. It's picked under Existing volume.
				</Notice>
			)}
			<ConfirmDialog
				open={confirming}
				title={
					staysPut ? (
						<>
							Run <InlineCode>{resource.name}</InlineCode> as one replica?
						</>
					) : (
						<>
							Move <InlineCode>{resource.name}</InlineCode> to {targetRegion}?
						</>
					)
				}
				description={
					staysPut ? (
						<>
							A service with a volume can't run more than one replica. Saving brings it down to one, turns autoscaling
							off and keeps it in <span className="whitespace-nowrap">{targetRegion}</span>.
						</>
					) : (
						[
							resource.type === ResourceType.JOB
								? `A job with a volume runs in the volume's region only. Saving moves it to ${targetRegion}.`
								: `A service with a volume runs as one replica in the volume's region. Saving moves it to one replica in ${targetRegion} and turns autoscaling off.`,
							...(leaves.length === 0 ? [] : [`It stops running in ${REGION_LIST.format(leaves)}.`]),
						].join(" ")
					)
				}
				confirmLabel={staysPut ? submitLabel : "Move and attach"}
				onConfirm={() => void save()}
				onClose={() => {
					setConfirming(false);
				}}
			/>
		</>
	);
}
