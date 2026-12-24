import { useState } from "react";
import { Link } from "react-router";
import type { DefaultJobConfig } from "@gen/loco/config/v1/config_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SheetBody, SheetFooter } from "@/components/design/Sheet";
import { Spinner } from "@/components/design/Spinner";
import { stepLabel } from "@/components/design/StepSlider";
import { useImageCheck } from "@/hooks/useImageCheck";
import { retainedJobText, useJobCreate } from "@/hooks/useJobCreate";
import { jobSettings, type JobDraft, type JobEdits, type RetainedJob } from "@/lib/drafts";
import { jobSettingsErrors, type JobSettings } from "@/lib/job-form";
import { envError, imageError } from "@/lib/new-resource";
import type { SizeOptions } from "@/lib/sizing";

import { DrawerSection, FooterError } from "./DrawerSection";
import { LimitFields, RegionFields, ScheduleFields, SizeFields } from "./JobSettingsFields";
import { CommandSection, EnvSection } from "./DraftSections";

function limitsSummary({ retries, timeoutSeconds }: JobSettings): string {
	return `${retries} ${retries === "1" ? "retry" : "retries"}, ${timeoutSeconds} seconds`;
}

/** The sections and footer of a job draft; the draft panel supplies the header. */
export function JobForm({
	env,
	draft,
	retained,
	retainedHref,
	defaults,
	sizes,
	regions,
	defaultRegion,
	holder,
	namesReady,
	namesProblem,
	onImage,
	onEdit,
	onRetain,
	onDeployed,
	onDiscard,
}: {
	env: Environment;
	draft: JobDraft;
	/** The job an unfinished deploy attempt created. */
	retained: RetainedJob | undefined;
	retainedHref: string | undefined;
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
	onRetain: (job: RetainedJob | undefined) => void;
	onDeployed: (resourceId: string) => void;
	onDiscard: () => void;
}) {
	const { isPending, error, create, clearError } = useJobCreate(env.workspaceId, env, onRetain);
	const [tried, setTried] = useState(false);
	const [sizeOpen, setSizeOpen] = useState(false);
	const [varsOpen, setVarsOpen] = useState(false);
	const [commandOpen, setCommandOpen] = useState(false);
	const [limitsOpen, setLimitsOpen] = useState(false);
	const imageCheck = useImageCheck(env.workspaceId, draft.image);
	const settings = jobSettings(draft, defaults, defaultRegion);
	const vars = draft.edits.vars ?? [];
	const errors = jobSettingsErrors(settings, defaults);
	const shownErrors = tried ? errors : {};
	const imageProblem = imageError(draft.image) ?? imageCheck.error;
	const varsProblem = envError(vars);
	const nameProblem = holder === null ? namesProblem : `${holder} already uses this name or slug.`;
	const problem = [...Object.values(errors), varsProblem, nameProblem].find((message) => message !== null) ?? null;
	const locked = isPending || retained !== undefined;
	const deployHeld = locked || !namesReady;
	const change = (edits: JobEdits) => {
		clearError();
		onEdit(edits);
	};
	const retainedText = retained === undefined || isPending ? null : retainedJobText(retained);
	const blocker = locked ? null : (namesProblem ?? (tried ? problem : null));
	const footerError = blocker ?? error ?? retainedText;
	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				setTried(true);
				if (errors.command !== undefined) setCommandOpen(true);
				if (errors.retries !== undefined || errors.timeoutSeconds !== undefined) setLimitsOpen(true);
				if (varsProblem !== null) setVarsOpen(true);
				const invalid = problem !== null || imageProblem !== null;
				if (invalid || deployHeld) return;
				void create({
					...settings,
					name: draft.name.trim(),
					description: draft.edits.description ?? "",
					image: draft.image,
					vars,
				}).then((resourceId) => {
					if (resourceId !== undefined) onDeployed(resourceId);
				});
			}}
		>
			<SheetBody className="gap-0 py-0">
				<div
					inert={locked}
					className="flex flex-col [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0"
				>
					{holder !== null && !locked && (
						<div>
							<Notice>
								{`${holder} already uses this name or slug in this workspace. Deploying this draft will fail; discard it and start again with another name.`}
							</Notice>
						</div>
					)}
					<div>
						<Field
							label="Container image"
							error={imageProblem}
							aside={
								imageCheck.checking ? (
									<span role="status" className="text-[12.5px] text-fg3">
										Checking the image…
									</span>
								) : undefined
							}
						>
							<Input
								autoFocus
								value={draft.image}
								className="font-mono"
								autoComplete="off"
								spellCheck={false}
								aria-invalid={imageProblem !== null}
								onChange={(e) => {
									clearError();
									onImage(e.target.value);
								}}
							/>
						</Field>
					</div>
					<DrawerSection title="Schedule">
						<ScheduleFields value={settings} errors={shownErrors} onChange={change} />
					</DrawerSection>
					<DrawerSection title="Regions">
						<RegionFields
							value={settings}
							errors={shownErrors}
							regions={regions}
							envName={env.name}
							onChange={change}
						/>
					</DrawerSection>
					<CollapsibleRow
						title="Size of a run"
						summary={`${stepLabel(sizes.cpu, settings.cpu)}, ${stepLabel(sizes.memory, settings.memory)}`}
						open={sizeOpen}
						onOpenChange={setSizeOpen}
					>
						<SizeFields value={settings} sizes={sizes} onChange={change} />
					</CollapsibleRow>
					<EnvSection
						env={env}
						rows={vars}
						open={varsOpen}
						onOpenChange={setVarsOpen}
						onChange={(rows) => {
							change({ vars: rows });
						}}
					/>
					<CommandSection
						value={settings}
						railpack={false}
						open={commandOpen}
						apiError={() => null}
						formError={shownErrors.command ?? null}
						onOpenChange={setCommandOpen}
						onChange={change}
					/>
					<CollapsibleRow
						title="Retries and time limit"
						summary={limitsSummary(settings)}
						open={limitsOpen}
						onOpenChange={setLimitsOpen}
					>
						<LimitFields value={settings} errors={shownErrors} onChange={change} />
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
				{retainedHref !== undefined && !isPending && (
					<Button variant="outline" nativeButton={false} render={<Link to={retainedHref} />}>
						Open resource
					</Button>
				)}
				<Button type="submit" className="max-w-full" disabled={deployHeld}>
					{isPending && <Spinner aria-hidden />}
					<span className="truncate">{`Deploy ${draft.name}`}</span>
				</Button>
			</SheetFooter>
		</form>
	);
}
