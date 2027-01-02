import { FactChips } from "@/components/design/FactChips";
import { volumeFacts } from "@/lib/volume";
import { useQuery } from "@connectrpc/connect-query";
import { ArrowLeftIcon } from "lucide-react";
import { use, useEffect, useRef, useState, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { listAppDomains } from "@gen/loco/domain/v1/domain-DomainService_connectquery";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { getResourceEnv, listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { SearchInput } from "@/components/design/SearchInput";
import { SettingsRow, SettingsRows } from "@/components/design/SettingsRow";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { DangerZone } from "@/components/design/DangerZone";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { useEnvironments } from "@/hooks/useEnvironment";
import { NEEDS_ADMIN } from "@/hooks/useMyScopes";
import { useRailpackStart } from "@/hooks/useRailpackStart";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { servedDomains } from "@/lib/new-resource";
import { isWorker, resourceConfiguration } from "@/lib/resource-regions";
import { sizeOptions } from "@/lib/sizing";
import { useVolumeEditor, type VolumeSave } from "@/pages/volume/useVolumeEditor";
import { VolumeEditor } from "@/pages/volume/VolumeEditor";
import { VolumeWarnings } from "@/pages/volume/VolumeWarnings";

import { ServingBanner } from "./Banners";
import { MANAGED_NOTICE_ID, ManagedNotice } from "./ManagedNotice";
import { isDeployed, type Notice as NoticeState, type RegionView } from "./model";
import { regionsWithDifferentVariables } from "./variables";
import { NetworkingSection } from "./NetworkingSection";
import {
	effectiveDraft,
	plainEnv,
	pinToVolume,
	changedFields,
	domainsChange,
	LIVE_ERROR_KEYS,
	planSave,
	variablesChanged,
	regionMapChanged,
	resolved,
	validateDraft,
	type Baseline,
	type DraftErrors,
	type SettingsDraft,
	savableDraft,
} from "./settings-draft";
import {
	CommandSection,
	GeneralSection,
	HealthSection,
	ImageSection,
	RegionsSection,
	ScalingSection,
	SectionError,
	SettingsSaveErrorsContext,
	SizeSection,
	ObservabilitySection,
	DeploymentSection,
} from "./SettingsSections";
import {
	DEFAULT_GROUP,
	GROUPS,
	GROUP_IDS,
	ROWS,
	SECTION_ORDER,
	changeSummary,
	firstErrorRow,
	groupChanges,
	groupOf,
	isGroupId,
	linkedTarget,
	searchHits,
	sectionId,
	type GroupId,
	type RowId,
} from "./settings-groups";
import { SourceSection } from "./SourceSection";
import { VariablesSection } from "./VariablesSection";

export const SETTINGS_FOCUSES = ["settings", "scaling"] as const;
export type SettingsFocus = (typeof SETTINGS_FOCUSES)[number];

const READ_ONLY_ID = "settings-read-only";

/** Rows whose open state the user changed, for the group and link they were changed under. */
interface RowToggles {
	scope: string;
	open: Partial<Record<RowId, boolean>>;
}

export function SettingsView({
	resource,
	secretsNotice,
	environmentId,
	regions,
	draft: edited,
	base,
	focus,
	canWrite,
	canDelete,
	canReadWorkspace,
	onDraft,
	onBack,
	onDelete,
	onSaved,
	saving,
	refusedFolder,
	leftover,
	onSave,
}: {
	resource: Resource;
	secretsNotice: ReactNode;
	environmentId: string;
	regions: RegionView[];
	draft: SettingsDraft;
	base: Baseline;
	focus: SettingsFocus;
	canWrite: boolean;
	canDelete: boolean;
	canReadWorkspace: boolean;
	onDraft: (draft: SettingsDraft) => void;
	onBack: () => void;
	onDelete: () => void;
	onSaved: (notice: NoticeState) => void;
	/** Whether a save, and the reload after it, is still running. */
	saving: boolean;
	/** Why the API refused the volume's folder, and the volume it was left holding, after the last save. */
	refusedFolder: { path: string; message: string } | null;
	leftover: string | null;
	/** Saves the draft; `validate` checks it against the variables and plan the save uses. */
	onSave: (
		draft: SettingsDraft,
		volume: VolumeSave,
		validate: (env: Record<string, string>, hasDeployments: boolean) => DraftErrors,
	) => Promise<Record<string, string>>;
}) {
	const location = useLocation();
	const navigate = useNavigate();
	const params = new URLSearchParams(location.search);
	const groupParam = params.get("group");
	// A link to one setting wins over the picked group; the scaling focus is a link to Scaling.
	const linked =
		linkedTarget(params.get("set"), location.hash) ??
		(focus === "scaling" ? { group: "compute" as const, only: "scaling" as const } : undefined);
	const group: GroupId = linked?.group ?? (isGroupId(groupParam) ? groupParam : DEFAULT_GROUP);
	const scope = `${group}:${linked?.only ?? ""}`;
	const [toggles, setToggles] = useState<RowToggles>({ scope, open: {} });
	const toggled = toggles.scope === scope ? toggles.open : {};
	const rowOpen = (row: RowId) => toggled[row] ?? (linked?.only === undefined || linked.only === row);
	const [query, setQuery] = useState("");
	// A link to one row brings it into view, when the page opens and when a later link names another row.
	const linkedId = linked?.only === undefined ? null : sectionId(linked.only);
	const linkToken = linkedId === null ? "" : `${location.key}:${linkedId}`;
	const [revealed, setRevealed] = useState<{ id: string; count: number } | null>(() =>
		linkedId === null ? null : { id: linkedId, count: 1 },
	);
	const [seenLink, setSeenLink] = useState(linkToken);
	if (linkToken !== seenLink) {
		setSeenLink(linkToken);
		if (linkedId !== null) {
			setToggles({ scope, open: {} });
			setRevealed({ id: linkedId, count: (revealed?.count ?? 0) + 1 });
		}
	}
	const [tried, setTried] = useState(false);
	const [confirming, setConfirming] = useState<"internal" | null>(null);
	const regionsQuery = useQuery(listRegions, { environmentId }, { enabled: canReadWorkspace && environmentId !== "" });
	const domainsQuery = useQuery(
		listAppDomains,
		{ environmentId },
		{ enabled: canReadWorkspace && environmentId !== "" },
	);
	const configQuery = useQuery(getConfig, {});
	const sizes = sizeOptions(configQuery.data?.sizeLimits);
	const managed = resource.partial !== undefined;
	const { environments } = useEnvironments();
	const environment = environments.find((candidate) => candidate.id === environmentId);
	// A source and run settings are saved per environment the resource is configured in.
	const sourceConfigured = resourceConfiguration(resource, environmentId) !== undefined;
	const sourceQuery = useQuery(
		getSource,
		{ resourceId: resource.id, environmentId },
		{ enabled: environmentId !== "" && sourceConfigured },
	);
	const savedSource = sourceQuery.data?.source;
	// The image is the user's to edit only once the API says no repository builds it.
	const imageEditable = sourceQuery.isSuccess && savedSource === undefined;
	const stored = savableDraft(edited, savedSource);
	const volume = useVolumeEditor({
		resource,
		environmentId,
		env: environment,
		edit: stored.volume,
		growth: stored.volumeSize,
	});
	// An attach shows the regions and scaling it leaves.
	const draft = pinToVolume(stored, base, volume.attach);
	const droppedImageEdit = savedSource !== undefined && edited.image !== undefined && edited.image !== base.image;
	const domains = resource.domains.filter((domain) => domain.environmentId === environmentId);
	const worker = isWorker(
		resource,
		regions.filter(isDeployed).flatMap((r) => (r.current === undefined ? [] : [r.current])),
		environmentId,
	);
	// A pending health edit keeps its section, and its error, even once only workers run.
	const showHealth = !worker || draft.health !== undefined;
	const readOnly = managed || !canWrite;
	// Fields stay locked until a save and the reload after it finish, so no edit is lost.
	const locked = readOnly || saving;
	// The variables editor, validation and the plan read the same variables.
	const envQuery = useQuery(
		getResourceEnv,
		{ resourceId: resource.id, environmentId },
		{ enabled: environmentId !== "" },
	);
	const env = envQuery.data?.env ?? {};
	const describedBy = managed ? MANAGED_NOTICE_ID : canWrite ? undefined : READ_ONLY_ID;
	const want = resolved(draft, base);
	const onRegions = Object.keys(want.regions).filter((r) => want.regions[r] === true);
	const served = servedDomains(domainsQuery.data?.appDomains ?? [], onRegions);
	const { activeOrgId } = useOrgWorkspace();
	const drafts = useDrafts(activeOrgId ?? "", resource.workspaceId, environmentId).drafts;
	const replicaLimit = sizes.replicas?.max ?? Number.POSITIVE_INFINITY;
	// Raw input stays in the draft; validation and the plan read the changes the pending list names.
	const effective = effectiveDraft(draft, base);
	const taken = useTakenKeys(
		resource.workspaceId,
		effective.name === undefined ? [] : [effective.name],
		drafts,
		resource.id,
	);
	const validate = (variables: Record<string, string>, hasDeployments: boolean) =>
		validateDraft(
			effective,
			base,
			regions,
			served,
			replicaLimit,
			variables,
			hasDeployments,
			taken.names,
			volume.problem,
		);
	const planned = planSave(regions, effective, base, plainEnv(env, effective));
	const namesUnavailable = effective.name !== undefined && !taken.ready;
	const errors = validate(env, planned.length > 0);
	const errorCount = Object.keys(errors).length;
	let disabledReason: string | null = null;
	if (taken.problem !== null) disabledReason = taken.problem;
	else if (namesUnavailable) disabledReason = "Resource names must load before saving";
	else if (tried && errorCount > 0)
		disabledReason = `Fix ${errorCount.toString()} ${errorCount === 1 ? "field" : "fields"} first`;
	const imageEdited = effective.image !== undefined;
	const railpack = useRailpackStart(imageEdited ? undefined : base.build, imageEdited ? undefined : savedSource);
	const changed = changedFields(draft, base);
	const changes = changeSummary(changed);
	const groupChange = Object.fromEntries(GROUP_IDS.map((id) => [id, groupChanges(id, changed)])) as Record<
		GroupId,
		ReturnType<typeof groupChanges>
	>;
	const runs = regions.some(isDeployed);
	const regionsRollOut = regionMapChanged(draft, base) && runs;
	// Variables saved where the service runs roll out, through the deployments planned or the API.
	const variablesRollOut = variablesChanged(effective) && runs;
	const volumeRollsOut = changed.has("volume") && runs;
	const redeploys = regionsRollOut || variablesRollOut || volumeRollsOut || planned.length > 0;
	const saveErrors = use(SettingsSaveErrorsContext);

	const volumeSummary = volume.attached
		? { name: volume.name, sizeGib: volume.values.size, path: volume.values.path }
		: undefined;
	const summaries = Object.fromEntries(
		(Object.keys(ROWS) as RowId[]).map((row) => [
			row,
			ROWS[row].summary({
				want,
				sizes,
				source: savedSource === undefined ? undefined : `${savedSource.repository} on ${savedSource.branch}`,
				railpack,
				hostnames: domains.map((d) => d.domain),
				worker,
				variables: Object.keys(plainEnv(env, effective)).toSorted(),
				regions: onRegions.toSorted(),
				volume: volumeSummary,
			}),
		]),
	) as Record<RowId, string>;

	// Opens a group from the address bar so a reload and a shared link land on it.
	const openGroup = (next: GroupId) => {
		const search = new URLSearchParams(location.search);
		search.set("tab", "settings");
		search.set("group", next);
		search.delete("set");
		void navigate({ search: search.toString() }, { replace: true, state: location.state as unknown });
	};
	const pickGroup = (next: GroupId) => {
		setQuery("");
		setToggles({ scope: `${next}:`, open: {} });
		openGroup(next);
		window.scrollTo(0, 0);
	};
	// Brings one section into view: its group opens with every row open, and the section takes focus.
	const reveal = (id: RowId | "general") => {
		const next = id === "general" ? id : groupOf(id);
		setQuery("");
		setToggles({ scope: `${next}:`, open: id === "general" ? {} : { [id]: true } });
		openGroup(next);
		setRevealed({ id: sectionId(id), count: (revealed?.count ?? 0) + 1 });
	};
	const focusedRef = useRef(0);
	// The section takes focus once its group is on screen; the address bar moves the group after this render.
	useEffect(() => {
		if (revealed === null || focusedRef.current === revealed.count) return;
		const section = document.getElementById(revealed.id);
		if (section === null) return;
		if (section.closest("[hidden]") !== null) return;
		focusedRef.current = revealed.count;
		section.focus({ preventScroll: true });
		section.scrollIntoView({ block: "start", behavior: "instant" });
	}, [revealed, group]);
	const submit = async () => {
		const failed = await onSave(stored, volume.plan(), validate);
		setTried(false);
		const first = SECTION_ORDER.find((id) => failed[sectionId(id)] !== undefined);
		if (first !== undefined) reveal(first);
	};
	const confirmDomains = () => {
		if (domainsChange(draft, base) === "remove") {
			setConfirming("internal");
			return;
		}
		setConfirming(null);
		void submit();
	};
	const change = (patch: Partial<SettingsDraft>) => {
		onDraft({ ...stored, ...patch });
	};
	const shownErrors: DraftErrors = tried
		? errors
		: Object.fromEntries(LIVE_ERROR_KEYS.map((key) => [key, errors[key]]));
	const props = { draft, base, errors: shownErrors, locked, describedBy, onChange: change };
	const deployed = regions.some(isDeployed);

	// Attached until a save detaches it.
	const held = volume.mount !== undefined || volume.attached;
	const lockNotice = (text: string) => held && <Notice tone="lock">{text}</Notice>;

	const bodies: Record<RowId, ReactNode> = {
		image: (
			<>
				{activeOrgId !== null && sourceConfigured && (
					<SourceSection
						noun="service"
						orgId={activeOrgId}
						workspaceId={resource.workspaceId}
						resourceId={resource.id}
						environmentId={environmentId}
						canWrite={canWrite}
						managed={managed}
					/>
				)}
				{droppedImageEdit && (
					<Notice tone="info">Your image change won't be saved, because this service builds from a repository.</Notice>
				)}
				{imageEditable && <ImageSection {...props} />}
				<VolumeWarnings resource={resource} environmentId={environmentId} />
			</>
		),
		command: <CommandSection {...props} workspaceId={resource.workspaceId} railpack={railpack} />,
		volume:
			environment === undefined ? null : (
				<VolumeEditor
					resource={resource}
					env={environment}
					volume={volume}
					canWrite={canWrite}
					disabled={saving}
					tried={tried}
					refusedFolder={refusedFolder}
					leftover={leftover}
					onEdit={(next) => {
						change({ volume: next });
					}}
					onGrow={(volumeSize) => {
						change({ volumeSize });
					}}
					onRemove={(next) => {
						change({ volume: next, volumeSize: undefined });
					}}
				/>
			),
		regions: (
			<>
				{lockNotice("One region while a volume is attached.")}
				<RegionsSection
					{...props}
					locked={locked || held}
					errors={errors}
					available={regionsQuery.data?.regions ?? []}
				/>
			</>
		),
		scaling: (
			<>
				{lockNotice("One replica while a volume is attached.")}
				<ScalingSection {...props} locked={locked || held} sizes={sizes} />
			</>
		),
		size: <SizeSection {...props} sizes={sizes} />,
		net: (
			<NetworkingSection
				{...props}
				domains={domains}
				appDomains={domainsQuery.data?.appDomains ?? []}
				regions={regionsQuery.data?.regions ?? []}
				served={served}
				worker={worker}
				deployed={deployed}
				onDomainsChanged={() => {
					onSaved({
						tone: "info",
						title: "Domain updated",
						message: "The running service uses it right away.",
					});
				}}
			/>
		),
		health: <HealthSection {...props} deployed={deployed} />,
		env: (
			<VariablesSection
				workspaceId={resource.workspaceId}
				resourceId={resource.id}
				resourceSlug={resource.slug}
				managed={managed}
				configured={sourceConfigured}
				differingRegions={regionsWithDifferentVariables(regions)}
				environmentId={environmentId}
				draft={draft}
				envQuery={envQuery}
				canWrite={canWrite && !saving}
				canReadWorkspace={canReadWorkspace}
				onChange={change}
			/>
		),
		observability: <ObservabilitySection {...props} deployed={deployed} />,
		deployment: <DeploymentSection {...props} />,
	};

	const searching = query.trim() !== "";
	const hits = searchHits(query, summaries);
	const rowsOf = (id: GroupId) => GROUPS[id].rows.filter((row) => row !== "health" || showHealth);
	const rowShown = (id: GroupId, row: RowId) => (searching ? hits.rows.has(row) : id === group);
	const groupShown = (id: GroupId) =>
		searching ? hits.groups.has(id) || rowsOf(id).some((row) => hits.rows.has(row)) : id === group;
	const nothingMatches = searching && !GROUP_IDS.some(groupShown);

	return (
		<div className="flex flex-col gap-5">
			<div className="flex items-center gap-3 border-b border-line pb-3.5">
				<Button variant="outline" size="sm" onClick={onBack}>
					<ArrowLeftIcon />
					Overview
				</Button>
				<h2 className="m-0 text-[18px] font-normal tracking-[-0.01em]">Settings</h2>
			</div>
			<ServingBanner regions={regions} />
			{managed && <ManagedNotice />}
			{secretsNotice}
			{!canWrite && (
				<Notice id={READ_ONLY_ID} tone="lock">
					You can view these settings. Changing them needs write access to this resource.
				</Notice>
			)}
			<div className="grid grid-cols-1 items-start gap-8 md:grid-cols-[170px_minmax(0,1fr)]">
				<nav aria-label="Settings groups" className="flex flex-row flex-wrap gap-0.5 md:sticky md:top-18 md:flex-col">
					<SearchInput
						aria-label="Find a setting"
						placeholder="Find a setting"
						value={query}
						className="mb-2.5 max-md:basis-full"
						onChange={(e) => {
							setQuery(e.target.value);
						}}
						onClear={() => {
							setQuery("");
						}}
					/>
					{GROUP_IDS.map((id) => (
						<button
							key={id}
							type="button"
							aria-current={!searching && group === id ? "true" : undefined}
							onClick={() => {
								pickGroup(id);
							}}
							className="flex h-8 items-center rounded-md px-2.5 text-left text-[13.5px] text-fg2 hover:bg-panel aria-[current=true]:bg-panel aria-[current=true]:font-medium aria-[current=true]:text-foreground"
						>
							{GROUPS[id].label}
							{(groupChange[id].rows.size > 0 || groupChange[id].plain.length > 0) && (
								<span role="img" aria-label="Unsaved changes" className="ml-auto size-[7px] rounded-full bg-warn" />
							)}
						</button>
					))}
				</nav>
				<div className="flex min-w-0 flex-col">
					{nothingMatches && <p className="m-0 text-fg3">No setting matches.</p>}
					{GROUP_IDS.map((id) => (
						<div key={id} id={`group-${id}`} hidden={!groupShown(id)} className="flex flex-col">
							<h3 id={`group-${id}-title`} className="m-0 mt-1 mb-3 text-[18px] font-medium tracking-[-0.01em]">
								{GROUPS[id].label}
							</h3>
							{id === "general" && (
								<section
									id={sectionId("general")}
									aria-labelledby="group-general-title"
									tabIndex={-1}
									className="mb-6 flex flex-col gap-4 outline-none"
									aria-describedby={saveErrors[sectionId("general")] === undefined ? undefined : "set-general-error"}
								>
									<SectionError id={sectionId("general")} />
									<GeneralSection {...props} canWrite={canWrite && !saving} readOnlyId={READ_ONLY_ID} />
								</section>
							)}
							{id === "danger" && (
								<section id="set-danger" aria-labelledby="group-danger-title" className="mb-6">
									<DangerZone
										title={
											<>
												Delete <InlineCode>{resource.name}</InlineCode>
											</>
										}
										description={
											managed ? (
												<>
													Deleting here causes drift with <InlineCode>loco.yaml</InlineCode>.
												</>
											) : (
												"Removes it from every region, along with its domains and variables."
											)
										}
										actionLabel="Delete resource"
										blockedReason={canDelete ? null : NEEDS_ADMIN}
										onAction={onDelete}
									/>
								</section>
							)}
							{GROUPS[id].rows.length > 0 && (
								<SettingsRows>
									{rowsOf(id).map((row) => (
										<SettingsRow
											key={row}
											hidden={!rowShown(id, row)}
											id={sectionId(row)}
											label={ROWS[row].label}
											summary={
												row === "volume" && volumeSummary !== undefined ? (
													<FactChips facts={volumeFacts(volumeSummary)} />
												) : (
													summaries[row]
												)
											}
											unsaved={groupChange[id].rows.has(row)}
											open={rowOpen(row)}
											describedBy={saveErrors[sectionId(row)] === undefined ? undefined : `${sectionId(row)}-error`}
											onToggle={() => {
												setToggles({ scope, open: { ...toggled, [row]: !rowOpen(row) } });
											}}
										>
											<SectionError id={sectionId(row)} />
											{bodies[row]}
										</SettingsRow>
									))}
								</SettingsRows>
							)}
						</div>
					))}
					{(changes.count > 0 || saving) && (
						<SaveBar
							count={changes.count}
							names={[changes.text]}
							saveLabel={redeploys ? "Save & redeploy" : "Save"}
							note={redeploys && held ? "With a volume, the resource is down briefly while it redeploys." : undefined}
							saving={saving}
							disabledReason={disabledReason}
							onDiscard={() => {
								onDraft({});
								setTried(false);
							}}
							onSave={() => {
								setTried(true);
								if (errorCount > 0) {
									const failing = firstErrorRow(Object.keys(errors));
									if (failing !== undefined) reveal(failing);
									return;
								}
								confirmDomains();
							}}
						/>
					)}
					<ConfirmDialog
						open={confirming === "internal"}
						title={
							<>
								Make <InlineCode>{resource.name}</InlineCode> internal?
							</>
						}
						description="Saving removes the domain below and redeploys, so the resource only answers inside the workspace."
						confirmLabel="Remove domain and save"
						onConfirm={() => {
							setConfirming(null);
							void submit();
						}}
						onClose={() => {
							setConfirming(null);
						}}
					>
						<ul className="m-0 flex list-none flex-col gap-1 p-0 font-mono text-[13px]">
							{domains.map((d) => (
								<li key={d.domain}>{d.domain}</li>
							))}
						</ul>
					</ConfirmDialog>
				</div>
			</div>
		</div>
	);
}
