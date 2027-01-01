import { useState } from "react";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { withCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { SheetBody } from "@/components/design/Sheet";
import { useStorageCreate } from "@/hooks/useStorageCreate";
import { storageRegion, type VolumeDraft, type VolumeEdits } from "@/lib/drafts";
import { sizeError, volumeRegionNote } from "@/lib/volume";
import { VolumeRegionCards, VolumeSizeInput } from "@/pages/volume/VolumeFields";

import { DraftFooter } from "./DraftFooter";
import { DrawerSection } from "./DrawerSection";

/** The sections and footer of a volume draft; the draft panel supplies the header. */
export function VolumeForm({
	workspaceId,
	env,
	draft,
	regions,
	defaultRegion,
	holder,
	onEdit,
	onCreated,
	onDiscard,
}: {
	workspaceId: string;
	env: Environment;
	draft: VolumeDraft;
	regions: RegionInfo[];
	defaultRegion: string;
	holder: string | null;
	onEdit: (edits: VolumeEdits) => void;
	onCreated: (resourceId: string) => void;
	onDiscard: () => void;
}) {
	const { isPending, error, create, clearError } = useStorageCreate(workspaceId, env);
	const [tried, setTried] = useState(false);
	const picked = storageRegion(draft, defaultRegion);
	const info = regions.find((region) => region.region === picked);
	// A default region that can't hold volumes is not picked for the user.
	const region = volumeRegionNote(info) === undefined ? picked : "";
	const size = draft.edits.sizeGib ?? "";
	const sizeProblem = sizeError(size);
	const problem = region === "" ? "Pick a region." : sizeProblem;
	const edit = (edits: VolumeEdits) => {
		clearError();
		onEdit(edits);
	};
	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				setTried(true);
				if (problem !== null || isPending) return;
				void create({
					name: draft.name,
					description: draft.edits.description ?? "",
					spec: { case: "volume", value: { region, sizeGib: Number(size) } },
				}).then((id) => {
					if (id !== undefined) onCreated(id);
				});
			}}
		>
			<SheetBody className="gap-0 py-0 [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0">
				{holder !== null && (
					<div>
						<Notice>
							{`${holder} already uses this name or slug in this workspace. Creating this draft will fail; discard it and start again with another name.`}
						</Notice>
					</div>
				)}
				<DrawerSection title="Region">
					{regions.length === 0 ? (
						<span className="text-[13px] text-fg3">{withCode`No cluster serves ${env.name} yet.`}</span>
					) : (
						<VolumeRegionCards
							regions={regions}
							value={region}
							onChange={(next) => {
								edit({ region: next });
							}}
						/>
					)}
					<span className="text-[12.5px] text-fg3">
						Files are stored in this region. It can't be changed after the volume is created.
					</span>
				</DrawerSection>
				<DrawerSection title="Size">
					<VolumeSizeInput
						value={size}
						hideLabel
						region={info}
						error={tried || size !== "" ? sizeProblem : null}
						onChange={(sizeGib) => {
							edit({ sizeGib });
						}}
					/>
					<span className="text-[12.5px] text-fg3">A volume can grow later, and never shrinks.</span>
				</DrawerSection>
			</SheetBody>
			<DraftFooter
				env={env}
				name={draft.name}
				error={(tried ? problem : null) ?? error}
				pending={isPending}
				onDiscard={onDiscard}
			/>
		</form>
	);
}
