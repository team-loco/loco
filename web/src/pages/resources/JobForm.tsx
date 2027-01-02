import { useState } from "react";
import { Link } from "react-router";
import type { DefaultJobConfig } from "@gen/loco/config/v1/config_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { SheetBody, SheetFooter } from "@/components/design/Sheet";
import { Spinner } from "@/components/design/Spinner";
import { stepLabel } from "@/components/design/StepSlider";
import { useImageCheck } from "@/hooks/useImageCheck";
import { deployErrorText, type useDraftDeploy } from "@/hooks/useDraftDeploy";
import { jobPlan } from "@/lib/deploy-plan";
import { jobSettings, type JobDraft, type JobEdits, type RetainedJob } from "@/lib/drafts";
import { leftText, unconfirmedDeployText } from "@/lib/first-deploy";
import { firstSourceError, sourceDockerfile, sourceErrors } from "@/lib/github-source";
import { jobSettingsErrors, type JobSettings } from "@/lib/job-form";
import { envError, imageError, type ApiField } from "@/lib/new-resource";
import type { SizeOptions } from "@/lib/sizing";

import { DrawerSection, FooterError, SECTION_GROUP_CLASS } from "./DrawerSection";
import { LimitFields, RegionFields, ScheduleFields, SizeFields } from "./JobSettingsFields";
import { CommandSection, DraftSourceSection, EnvSection } from "./DraftSections";
import { useDraftVolume, VolumeDraftSection } from "./VolumeDraftSection";

function limitsSummary({ retries, timeoutSeconds }: JobSettings): string {
	return `${retries} ${retries === "1" ? "retry" : "retries"}, ${timeoutSeconds} seconds`;
}

/** The sections and footer of a job draft; the draft panel supplies the header. */
export function JobForm({
	orgId,
	env,
	draft,
	retained,
	deployment,
	resourceHref,
	defaults,
	sizes,
	regions,
	defaultRegion,
	holder,
	namesReady,
	namesProblem,
	onImage,
	onEdit,
	onDeployed,
	onDiscard,
}: {
	orgId: string;
	env: Environment;
	draft: JobDraft;
	/** The job an unfinished deploy of its image created. */
	retained: RetainedJob | undefined;
	deployment: ReturnType<typeof useDraftDeploy>;
	resourceHref: string | undefined;
	defaults: DefaultJobConfig;
	sizes: SizeOptions;
	regions: RegionInfo[];
	defaultRegion: string;
	/** The resource that already has the draft's name or slug. */
	holder: string | null;
	namesReady: boolean;
	namesProblem: string | null;
	onImage: (image: string) => void;
	onEdit: (edits: JobEdits) => void;
	onDeployed: (resourceId: string) => void;
	onDiscard: () => void;
}) {
	const { isPending, deployError, deploy, created, retrying, sourceLocked, requestLocked } = deployment;
	const { source } = draft.edits;
	const [tried, setTried] = useState(false);
	const [sourceOpen, setSourceOpen] = useState(
		() => source !== undefined && firstSourceError(sourceErrors(source)) !== null,
	);
	const [sizeOpen, setSizeOpen] = useState(false);
	const [varsOpen, setVarsOpen] = useState(false);
	const [commandOpen, setCommandOpen] = useState(false);
	const [limitsOpen, setLimitsOpen] = useState(false);
	const imageCheck = useImageCheck(env.workspaceId, draft.image);
	const typed = jobSettings(draft, defaults, defaultRegion);
	// A volume holds the job to one region.
	const settings = draft.edits.volume === undefined ? typed : { ...typed, regions: typed.regions.slice(0, 1) };
	const volume = useDraftVolume(env.workspaceId, "job", draft, draft.edits.volume, settings.regions[0], regions);
	const [volumeOpen, setVolumeOpen] = useState(false);
	const vars = draft.edits.vars ?? [];
	const errors = jobSettingsErrors(settings, defaults);
	const shownErrors = tried ? errors : {};
	const apiError = (field: ApiField) => (deployError?.field?.field === field ? deployError.field.message : null);
	const sourceProblem = source === undefined ? null : firstSourceError(sourceErrors(source));
	const imageProblem = source === undefined ? (imageError(draft.image) ?? imageCheck.error) : null;
	const varsProblem = envError(vars);
	// A job an earlier attempt created holds its own name.
	const nameTaken = holder === null ? namesProblem : `${holder} already uses this name or slug.`;
	const nameProblem = created ? null : nameTaken;
	const problem =
		[sourceProblem, ...Object.values(errors), varsProblem, nameProblem].find((message) => message !== null) ?? null;
	// The regions stay editable between attempts; the rest locks once the job exists.
	const held = isPending || retained !== undefined;
	const locked = held || created;
	const deployHeld = held || !namesReady;
	const failure = retained?.failure === "left" ? leftText("job") : unconfirmedDeployText("job");
	const retainedText = retained === undefined || isPending ? null : failure;
	const nameBlocker = created ? null : namesProblem;
	const blocker = held ? null : (nameBlocker ?? (tried ? problem : null));
	const footerError = blocker ?? deployErrorText(deployError) ?? retainedText;
	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				setTried(true);
				if (sourceProblem !== null) setSourceOpen(true);
				if (errors.command !== undefined) setCommandOpen(true);
				if (errors.retries !== undefined || errors.timeoutSeconds !== undefined) setLimitsOpen(true);
				if (varsProblem !== null) setVarsOpen(true);
				const invalid = problem !== null || imageProblem !== null;
				const volumeInvalid = (volume?.problem ?? null) !== null;
				if (volumeInvalid) setVolumeOpen(true);
				if (invalid || deployHeld || volumeInvalid) return;
				const form = {
					...settings,
					name: draft.name.trim(),
					description: draft.edits.description ?? "",
					image: draft.image,
					vars,
				};
				const plan = jobPlan(env.workspaceId, env, form, source, volume?.plan(settings.regions[0] ?? ""));
				void deploy(plan).then(({ error, resourceId }) => {
					if (error === null && resourceId !== undefined) {
						onDeployed(resourceId);
						return;
					}
					const field = error?.field?.field;
					if (error?.atSource === true) setSourceOpen(true);
					if (field === "command" || field === "args") setCommandOpen(true);
					if (field === "cpu" || field === "memory") setSizeOpen(true);
				});
			}}
		>
			<SheetBody className="gap-0 py-0 [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0">
				{holder !== null && !locked && (
					<div>
						<Notice>
							{`${holder} already uses this name or slug in this workspace. Deploying this draft will fail; discard it and start again with another name.`}
						</Notice>
					</div>
				)}
				<div inert={held}>
					<DraftSourceSection
						orgId={orgId}
						workspaceId={env.workspaceId}
						source={source}
						errors={tried && source !== undefined ? sourceErrors(source) : undefined}
						sourceDisabled={isPending || sourceLocked}
						open={sourceOpen}
						onOpenChange={setSourceOpen}
						onSource={(next) => {
							onEdit({ source: next });
						}}
						image={draft.image}
						imageError={apiError("image") ?? imageProblem}
						checkingImage={imageCheck.checking}
						onImage={onImage}
					/>
				</div>
				<div inert={locked}>
					<DrawerSection title="Schedule">
						<ScheduleFields value={settings} errors={shownErrors} onChange={onEdit} />
					</DrawerSection>
				</div>
				<div inert={held}>
					<DrawerSection title="Regions">
						<RegionFields
							value={settings}
							errors={shownErrors}
							regions={regions}
							envName={env.name}
							onChange={(edits) => {
								// With a volume, picking a region moves the job there.
								const added = edits.regions?.filter((region) => !settings.regions.includes(region));
								if (volume === undefined || added === undefined) onEdit(edits);
								else if (added.length > 0) onEdit({ ...edits, regions: added });
							}}
						/>
					</DrawerSection>
				</div>
				<div inert={locked} className={SECTION_GROUP_CLASS}>
					<CollapsibleRow
						title="Size of a run"
						summary={`${stepLabel(sizes.cpu, settings.cpu)}, ${stepLabel(sizes.memory, settings.memory)}`}
						open={sizeOpen}
						onOpenChange={setSizeOpen}
					>
						<SizeFields value={settings} sizes={sizes} onChange={onEdit} />
					</CollapsibleRow>
				</div>
				<div inert={locked} className={SECTION_GROUP_CLASS}>
					<VolumeDraftSection
						noun="job"
						volume={volume}
						open={volumeOpen}
						tried={tried}
						onOpenChange={setVolumeOpen}
						onChange={(next) => {
							onEdit({ volume: next });
						}}
					/>
				</div>
				<div inert={held || requestLocked} className={SECTION_GROUP_CLASS}>
					<EnvSection
						env={env}
						rows={vars}
						open={varsOpen}
						onOpenChange={setVarsOpen}
						onChange={(rows) => {
							onEdit({ vars: rows });
						}}
					/>
					<CommandSection
						value={settings}
						railpack={source !== undefined && sourceDockerfile(source) === undefined}
						job
						open={commandOpen}
						apiError={apiError}
						formError={shownErrors.command ?? null}
						onOpenChange={setCommandOpen}
						onChange={onEdit}
					/>
				</div>
				<div inert={locked} className={SECTION_GROUP_CLASS}>
					<CollapsibleRow
						title="Retries and time limit"
						summary={limitsSummary(settings)}
						open={limitsOpen}
						onOpenChange={setLimitsOpen}
					>
						<LimitFields value={settings} errors={shownErrors} onChange={onEdit} />
					</CollapsibleRow>
				</div>
			</SheetBody>
			<SheetFooter className="flex-wrap items-center">
				<span className="flex min-w-0 flex-1 flex-col gap-0.5 text-[12.5px] text-fg3 max-sm:basis-full">
					<span>
						To <InlineCode>{env.slug}</InlineCode>
					</span>
					<FooterError message={footerError} />
				</span>
				<Button type="button" variant="destructive-outline" disabled={isPending} onClick={onDiscard}>
					Discard draft
				</Button>
				{resourceHref !== undefined && !isPending && (
					<Button variant="outline" nativeButton={false} render={<Link to={resourceHref} />}>
						Open resource
					</Button>
				)}
				<Button type="submit" className="max-w-full" disabled={deployHeld}>
					{isPending && <Spinner aria-hidden />}
					<span className="truncate">{retrying ? "Retry deployment" : `Deploy ${draft.name}`}</span>
				</Button>
			</SheetFooter>
		</form>
	);
}
