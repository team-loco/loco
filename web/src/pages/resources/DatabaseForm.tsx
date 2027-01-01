import type { DatabaseConfig } from "@gen/loco/config/v1/config_pb";
import { DatabaseEngine } from "@gen/loco/database/v1/database_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { FactsStrip } from "@/components/design/FactsStrip";
import { withCode } from "@/components/design/InlineCode";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { storageRegion, type DatabaseDraft, type DatabaseEdits } from "@/lib/drafts";
import { formatCpu, formatMemory, parseCpuMilli, parseMemMi } from "@/lib/quantity";
import { DEPLOY_OUTAGE, sizeError } from "@/lib/volume";
import { VolumeRegionCards, VolumeSizeInput } from "@/pages/volume/VolumeFields";

import { DraftForm } from "./DraftForm";
import { DrawerSection } from "./DrawerSection";

const ENGINE_NAMES: Partial<Record<DatabaseEngine, string>> = {
	[DatabaseEngine.POSTGRESQL]: "PostgreSQL",
	[DatabaseEngine.REDIS]: "Redis",
	[DatabaseEngine.MONGODB]: "MongoDB",
};

function enginePrompt(offered: number): string {
	return offered === 0 ? "This Loco server offers no databases." : "Pick an engine.";
}

/** The sections and footer of a database draft; the draft panel supplies the header. */
export function DatabaseForm({
	workspaceId,
	env,
	draft,
	engines,
	regions,
	defaultRegion,
	holder,
	onEdit,
	onCreated,
	onDiscard,
}: {
	workspaceId: string;
	env: Environment;
	draft: DatabaseDraft;
	engines: readonly DatabaseConfig[];
	regions: RegionInfo[];
	defaultRegion: string;
	holder: string | null;
	onEdit: (edits: DatabaseEdits) => void;
	onCreated: (resourceId: string) => void;
	onDiscard: () => void;
}) {
	const named = engines.filter((other) => ENGINE_NAMES[other.engine] !== undefined);
	// A draft that names no engine starts on the first; one whose engine isn't offered has none.
	const wanted = draft.edits.engine ?? named[0]?.engine;
	const engine = named.find((other) => other.engine === wanted);
	// A default region that can't take a volume is not picked for the user.
	const region = storageRegion(draft, regions, defaultRegion);
	const info = regions.find((other) => other.region === region);
	const size = draft.edits.sizeGib ?? engine?.defaultDiskGib.toString() ?? "";
	const sizeProblem = sizeError(size);
	const settingsProblem = region === "" ? "Pick a region." : sizeProblem;
	const problem = engine === undefined ? enginePrompt(named.length) : settingsProblem;
	return (
		<DraftForm
			workspaceId={workspaceId}
			env={env}
			name={draft.name}
			holder={holder}
			problem={problem}
			input={() => ({
				name: draft.name,
				description: "",
				spec: {
					case: "database",
					value: { engine: engine?.engine ?? DatabaseEngine.UNSPECIFIED, region, diskGib: Number(size) },
				},
			})}
			onCreated={onCreated}
			onDiscard={onDiscard}
		>
			{({ tried, clearError }) => {
				const edit = (edits: DatabaseEdits) => {
					clearError();
					onEdit(edits);
				};
				return (
					<>
						<DrawerSection title="Engine">
							{named.length > 0 && (
								<SegmentedChoice
									label="Engine"
									options={named.map((other) => ({
										value: other.engine.toString(),
										label: ENGINE_NAMES[other.engine] ?? "",
									}))}
									value={engine?.engine.toString() ?? ""}
									onChange={(next) => {
										const picked = named.find((other) => other.engine.toString() === next);
										if (picked !== undefined) edit({ engine: picked.engine });
									}}
								/>
							)}
							{engine === undefined && !tried && (
								<span className="text-[13px] text-fg2">{enginePrompt(named.length)}</span>
							)}
							{engine !== undefined && (
								<FactsStrip
									facts={[
										{ label: "Version", value: engine.version },
										{ label: "CPU", value: formatCpu(parseCpuMilli(engine.cpu)) },
										{ label: "Memory", value: formatMemory(parseMemMi(engine.memory)) },
									]}
								/>
							)}
							<span className="text-[12.5px] text-fg3">It has one replica and no public address. {DEPLOY_OUTAGE}</span>
						</DrawerSection>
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
								The database runs and keeps its files in this region. It can't be changed after it is created.
							</span>
						</DrawerSection>
						<DrawerSection title="Disk size">
							<VolumeSizeInput
								value={size}
								hideLabel
								region={info}
								error={tried || size !== "" ? sizeProblem : null}
								onChange={(sizeGib) => {
									edit({ sizeGib });
								}}
							/>
							<span className="text-[12.5px] text-fg3">
								The files are on a volume of their own. It can grow later, and never shrinks.
							</span>
						</DrawerSection>
					</>
				);
			}}
		</DraftForm>
	);
}
