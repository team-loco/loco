import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { withCode } from "@/components/design/InlineCode";
import { storageRegion, type VolumeDraft, type VolumeEdits } from "@/lib/drafts";
import { sizeError, volumeRegionNote } from "@/lib/volume";
import { VolumeRegionCards, VolumeSizeInput } from "@/pages/volume/VolumeFields";

import { DraftForm } from "./DraftForm";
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
	const picked = storageRegion(draft, defaultRegion);
	const info = regions.find((region) => region.region === picked);
	// A default region that can't hold volumes is not picked for the user.
	const region = volumeRegionNote(info) === undefined ? picked : "";
	const size = draft.edits.sizeGib ?? "";
	const sizeProblem = sizeError(size);
	const problem = region === "" ? "Pick a region." : sizeProblem;
	return (
		<DraftForm
			workspaceId={workspaceId}
			env={env}
			name={draft.name}
			holder={holder}
			problem={problem}
			input={() => ({
				name: draft.name,
				description: draft.edits.description ?? "",
				spec: { case: "volume", value: { region, sizeGib: Number(size) } },
			})}
			onCreated={onCreated}
			onDiscard={onDiscard}
		>
			{({ tried, clearError }) => {
				const edit = (edits: VolumeEdits) => {
					clearError();
					onEdit(edits);
				};
				return (
					<>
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
					</>
				);
			}}
		</DraftForm>
	);
}
