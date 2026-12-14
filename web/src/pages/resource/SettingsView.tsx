import { useQuery } from "@connectrpc/connect-query";
import { ArrowLeftIcon } from "lucide-react";
import { use, useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { listAppDomains } from "@gen/loco/domain/v1/domain-DomainService_connectquery";
import { getResourceEnv, listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { DangerZone } from "@/components/design/DangerZone";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { NEEDS_ADMIN } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { servedDomains } from "@/lib/new-resource";
import { isWorker, resourceConfiguration } from "@/lib/resource-regions";
import { sizeOptions } from "@/lib/sizing";
import { cn } from "@/lib/utils";

import { ServingBanner } from "./Banners";
import { MANAGED_NOTICE_ID, ManagedNotice } from "./ManagedNotice";
import { isDeployed, type Notice as NoticeState, type RegionView } from "./model";
import { regionsWithDifferentVariables } from "./variables";
import { NetworkingSection } from "./NetworkingSection";
import {
	effectiveDraft,
	plainEnv,
	changeNames,
	domainsChange,
	LIVE_ERROR_KEYS,
	planSave,
	regionMapChanged,
	resolved,
	validateDraft,
	type Baseline,
	type DraftErrors,
	type SettingsDraft,
} from "./settings-draft";
import {
	CommandSection,
	GeneralSection,
	HEALTH_SECTION_ID,
	HealthSection,
	ImageSection,
	RegionsSection,
	ScalingSection,
	SettingsBlock,
	SettingsSaveErrorsContext,
	SizeSection,
	ObservabilitySection,
	DeploymentSection,
} from "./SettingsSections";
import { sectionInView } from "./SettingsNav";
import { SourceSection } from "./SourceSection";
import { VariablesSection } from "./VariablesSection";

export const SETTINGS_FOCUSES = ["settings", "scaling"] as const;
export type SettingsFocus = (typeof SETTINGS_FOCUSES)[number];

const READ_ONLY_ID = "settings-read-only";

const NAV = [
	{ id: "set-image", label: "Image" },
	{ id: "set-source", label: "Source" },
	{ id: "set-command", label: "Start command" },
	{ id: "set-scaling", label: "Scaling" },
	{ id: "set-size", label: "Size" },
	{ id: "set-env", label: "Variables" },
	{ id: "set-deployment", label: "Deployment behavior" },
	{ id: "set-observability", label: "Observability" },
	{ id: "set-net", label: "Networking" },
	{ id: HEALTH_SECTION_ID, label: "Health check" },
	{ id: "set-regions", label: "Regions" },
	{ id: "set-general", label: "General" },
	{ id: "set-danger", label: "Danger zone" },
];

function scrollToSection(node: HTMLElement | null) {
	node?.scrollIntoView({ block: "start", behavior: "instant" });
}

function scrollToHash(node: HTMLElement | null, behavior: ScrollBehavior) {
	const id = window.location.hash.slice(1);
	if (node !== null && id !== "")
		node.querySelector(`#${CSS.escape(id)}`)?.scrollIntoView({ block: "start", behavior });
}

const USER_INPUTS = ["wheel", "touchmove", "keydown", "pointerdown"] as const;

export function SettingsView({
	resource,
	secretsNotice,
	environmentId,
	regions,
	draft,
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
	/** Saves the draft; `validate` checks it against the variables and plan the save uses. */
	onSave: (
		draft: SettingsDraft,
		validate: (env: Record<string, string>, hasDeployments: boolean) => DraftErrors,
	) => Promise<void>;
}) {
	const [current, setCurrent] = useState(() => {
		const linked = NAV.find((n) => `#${n.id}` === window.location.hash);
		return focus === "scaling" ? "set-scaling" : (linked?.id ?? "set-image");
	});
	// A clicked or linked section stays highlighted until the user scrolls again.
	const pinnedRef = useRef(focus === "scaling" || window.location.hash !== "");
	// Deep links correct instantly; a menu click corrects with the page's motion preference.
	const correctionRef = useRef<ScrollBehavior>("instant");
	const sectionsRef = useCallback((node: HTMLElement | null) => {
		scrollToHash(node, correctionRef.current);
		if (node === null) return;
		const follow = () => {
			if (pinnedRef.current) return;
			const id = sectionInView(NAV.map((n) => n.id));
			if (id !== undefined) setCurrent(id);
		};
		const release = () => {
			pinnedRef.current = false;
		};
		document.addEventListener("scroll", follow, { capture: true, passive: true });
		for (const type of USER_INPUTS) document.addEventListener(type, release, { passive: true });
		// Sections that load later move a linked section; keep it in place until the user scrolls.
		const resize = new ResizeObserver(() => {
			if (pinnedRef.current)
				requestAnimationFrame(() => {
					scrollToHash(node, correctionRef.current);
				});
			follow();
		});
		resize.observe(node);
		return () => {
			resize.disconnect();
			document.removeEventListener("scroll", follow, { capture: true });
			for (const type of USER_INPUTS) document.removeEventListener(type, release);
		};
	}, []);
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
	// A source is saved per environment the resource is configured in.
	const sourceConfigured = resourceConfiguration(resource, environmentId) !== undefined;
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
		validateDraft(effective, base, regions, served, replicaLimit, variables, hasDeployments, taken.names);
	const planned = planSave(regions, effective, base, plainEnv(env, effective));
	const namesUnavailable = effective.name !== undefined && !taken.ready;
	const errors = validate(env, planned.length > 0);
	const errorCount = Object.keys(errors).length;
	let disabledReason: string | null = null;
	if (taken.problem !== null) disabledReason = taken.problem;
	else if (namesUnavailable) disabledReason = "Resource names must load before saving";
	else if (tried && errorCount > 0)
		disabledReason = `Fix ${errorCount.toString()} ${errorCount === 1 ? "field" : "fields"} first`;
	const changes = changeNames(draft, base);
	const count = changes.length;
	const redeploys = regionMapChanged(draft, base) || planned.length > 0;
	const saveErrors = use(SettingsSaveErrorsContext);
	const wasSavingRef = useRef(saving);
	useEffect(() => {
		const finished = wasSavingRef.current && !saving;
		wasSavingRef.current = saving;
		if (!finished) return;
		const first = NAV.find(({ id }) => saveErrors[id] !== undefined);
		if (first === undefined) return;
		pinnedRef.current = false;
		const section = document.getElementById(first.id);
		section?.focus({ preventScroll: true });
		scrollToSection(section);
	}, [saveErrors, saving]);
	const submit = async () => {
		await onSave(draft, validate);
		setTried(false);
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
		onDraft({ ...draft, ...patch });
	};
	const shownErrors: DraftErrors = tried
		? errors
		: Object.fromEntries(LIVE_ERROR_KEYS.map((key) => [key, errors[key]]));
	const props = { draft, base, errors: shownErrors, locked, describedBy, onChange: change };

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
				<nav aria-label="Settings sections" className="flex flex-row flex-wrap gap-0.5 md:sticky md:top-18 md:flex-col">
					{NAV.filter((n) => showHealth || n.id !== HEALTH_SECTION_ID).map((n) => (
						<a
							key={n.id}
							href={`#${n.id}`}
							aria-current={current === n.id ? "true" : undefined}
							onClick={() => {
								pinnedRef.current = true;
								correctionRef.current = "auto";
								setCurrent(n.id);
							}}
							className={cn(
								"flex h-8 items-center rounded-md px-2.5 text-[13.5px] text-fg2 hover:bg-panel aria-[current=true]:bg-panel aria-[current=true]:font-medium aria-[current=true]:text-foreground",
							)}
						>
							{n.label}
						</a>
					))}
				</nav>
				<div ref={sectionsRef} className="flex min-w-0 flex-col">
					<ImageSection {...props} />
					{activeOrgId !== null && sourceConfigured && (
						<SourceSection
							variant="settings"
							orgId={activeOrgId}
							workspaceId={resource.workspaceId}
							resourceId={resource.id}
							environmentId={environmentId}
							regions={regions}
							canWrite={canWrite}
							managed={managed}
						/>
					)}
					<CommandSection {...props} workspaceId={resource.workspaceId} />
					<ScalingSection {...props} sizes={sizes} sectionRef={focus === "scaling" ? scrollToSection : undefined} />
					<SizeSection {...props} sizes={sizes} />
					<VariablesSection
						workspaceId={resource.workspaceId}
						resourceId={resource.id}
						resourceSlug={resource.slug}
						managed={managed}
						deployed={regions.some(isDeployed)}
						differingRegions={regionsWithDifferentVariables(regions)}
						environmentId={environmentId}
						draft={draft}
						envQuery={envQuery}
						canWrite={canWrite && !saving}
						canReadWorkspace={canReadWorkspace}
						onChange={change}
					/>
					<DeploymentSection {...props} />
					<ObservabilitySection {...props} />
					<NetworkingSection
						{...props}
						domains={domains}
						appDomains={domainsQuery.data?.appDomains ?? []}
						regions={regionsQuery.data?.regions ?? []}
						served={served}
						worker={worker}
						onDomainsChanged={() => {
							onSaved({
								tone: "info",
								title: "Domain updated",
								message: "The running service uses it right away.",
							});
						}}
					/>
					{showHealth && <HealthSection {...props} deployed={regions.some(isDeployed)} />}
					<RegionsSection {...props} errors={errors} available={regionsQuery.data?.regions ?? []} />
					<GeneralSection {...props} canWrite={canWrite && !saving} readOnlyId={READ_ONLY_ID} />
					<SettingsBlock id="set-danger" title="Danger zone">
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
					</SettingsBlock>
					{(count > 0 || saving) && (
						<SaveBar
							count={count}
							names={changes}
							saveLabel={redeploys ? "Save & redeploy" : "Save"}
							saving={saving}
							disabledReason={disabledReason}
							onDiscard={() => {
								onDraft({});
								setTried(false);
							}}
							onSave={() => {
								setTried(true);
								if (errorCount > 0) return;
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
