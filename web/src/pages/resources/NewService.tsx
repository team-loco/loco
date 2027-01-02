import { useQuery as useRpcQuery } from "@connectrpc/connect-query";
import { toast } from "@/lib/toast";
import { useSessionForm } from "@/hooks/useSessionForm";
import { InfoIcon } from "lucide-react";
import { Code, ConnectError } from "@connectrpc/connect";
import { useRef, useState, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";
import { cn } from "@/lib/utils";
import { useQueryState } from "nuqs";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { DefaultServiceConfig } from "@gen/loco/config/v1/config_pb";
import { listAppDomains } from "@gen/loco/domain/v1/domain-DomainService_connectquery";
import type { AppDomain, ResourceDomain } from "@gen/loco/domain/v1/domain_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { getResource, listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { failedRead, useHeldReads } from "@/hooks/useHeldError";
import { ErrorState } from "@/components/design/ErrorState";
import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineInput } from "@/components/design/InlineInput";
import { Input } from "@/components/design/Input";
import { AppDomainInput } from "@/components/design/AppDomainInput";
import { SliderValue, StepSlider, stepLabel } from "@/components/design/StepSlider";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/design/Popover";
import { Notice } from "@/components/design/Notice";
import { Sheet, SheetBody, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { Skeleton } from "@/components/design/Skeleton";
import { SoonTag } from "@/components/design/SoonTag";
import { AutoscalingSwitch, autoscales, ScalingFields } from "@/components/design/ScalingFields";
import { Switch } from "@/components/design/Switch";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { Spinner } from "@/components/design/Spinner";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useDomainAvailability } from "@/hooks/useDomainAvailability";
import { useImageCheck } from "@/hooks/useImageCheck";
import { useDrafts } from "@/hooks/useDrafts";
import { useExposedPort } from "@/hooks/useExposedPort";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useTakenKeys, type TakenKeys } from "@/hooks/useTakenKeys";
import {
	draftIsPublic,
	draftRegions,
	draftsKey,
	serviceSizing,
	type DraftEdits,
	type ImageDraft,
	type RetainedJob,
	type ServiceDraft,
	isStorageDraft,
} from "@/lib/drafts";
import {
	EMPTY_SOURCE,
	firstSourceError,
	parseSourceForm,
	sourceErrors,
	type SourceForm,
	sourceDockerfile,
} from "@/lib/github-source";
import { useRepositoryBlockedReason } from "@/hooks/useGitHubConnect";
import { DRAFT_PARAM, resourcePath } from "@/lib/routes";
import {
	blockedNotice,
	firstError,
	imageError,
	nameFromImage,
	suggestedNames,
	servedDomains,
	validateForm,
	type ApiField,
	type HealthForm,
	type NewResourceForm,
} from "@/lib/new-resource";
import { sizeOptions, type SizeOptions } from "@/lib/sizing";
import { derivedSlugError, nameError, slug as slugOf } from "@/lib/slug";
import { deployErrorText, useDraftDeploy } from "@/hooks/useDraftDeploy";
import { servicePlan } from "@/lib/deploy-plan";
import { SourceFields } from "@/pages/resource/SourceFields";
import { useDraftVolume, VolumeDraftSection } from "./VolumeDraftSection";
import { BucketForm } from "./BucketForm";
import { DatabaseForm } from "./DatabaseForm";
import { CommandSection, DraftSourceSection, EnvSection } from "./DraftSections";
import { JobForm } from "./JobForm";
import { TypeChip } from "./TypeChip";
import { DiscardDraftDialog } from "./DiscardDraftDialog";
import { DrawerSection, FooterError, SECTION_GROUP_CLASS } from "./DrawerSection";
import { InlineCode, withCode } from "@/components/design/InlineCode";

const SKELETON_ROWS = 6;
const REGION_POLL_MS = 15_000;
const NON_DIGITS_RE = /\D/g;
const MAX_NAME_LENGTH = 63;
const NO_NAMES: ReadonlySet<string> = new Set();
const NETWORK_PUBLIC = "public";
const NETWORK_INTERNAL = "internal";

export type ServiceKind = "image" | "repository";
function kindOptions(repositoryBlocked: string | null) {
	return [
		{ value: "image", label: "Container image" },
		{ value: "repository", label: "Repository", disabled: repositoryBlocked !== null },
	];
}

interface DialogForm {
	image: string;
	source: SourceForm;
	editedName: string | null;
}
const EMPTY_FORM: DialogForm = { image: "", source: EMPTY_SOURCE, editedName: null };

function parseForm(value: unknown): DialogForm {
	if (typeof value !== "object" || value === null) return EMPTY_FORM;
	const { image, source, editedName } = value as Record<string, unknown>;
	return {
		image: typeof image === "string" ? image : "",
		source: parseSourceForm(source) ?? EMPTY_SOURCE,
		editedName: typeof editedName === "string" ? editedName : null,
	};
}

const COMMAND_FIELDS: ReadonlySet<ApiField> = new Set(["command", "args"]);

const DIALOG_COPY = {
	service: { title: "New resource", placeholder: "ghcr.io/acme/web:1.4.2", formKey: "new-service" },
	job: { title: "New job", placeholder: "ghcr.io/acme/backup:1.4.2", formKey: "new-job" },
};

/** The dialog that starts a service or job draft from an image or a repository. */
export function NewImageResource({
	type,
	kind: chosenKind,
	onKind,
	orgId,
	workspaceId,
	env,
	loading,
	onClose,
	onCreated,
}: {
	type: ImageDraft["type"];
	kind: ServiceKind;
	onKind: (kind: ServiceKind) => void;
	orgId: string;
	workspaceId: string;
	env: Environment | undefined;
	loading: boolean;
	onClose: () => void;
	onCreated: (draftId: string) => void;
}) {
	const store = useDrafts(orgId, workspaceId, env?.id);
	const repositoryBlocked = useRepositoryBlockedReason(orgId);
	const kind = repositoryBlocked === null ? chosenKind : "image";
	const copy = DIALOG_COPY[type];
	// The dialog edits its own copy, saved to the tab's session when storage allows.
	const [form, updateForm, clearForm] = useSessionForm(`loco:${copy.formKey}:${workspaceId}`, parseForm);
	const { image, source, editedName } = form;
	const editForm = (patch: (current: DialogForm) => Partial<DialogForm>) => {
		updateForm((current) => ({ ...current, ...patch(current) }));
	};
	const continuedRef = useRef(false);
	// Only a valid image gives a name, and only a name is looked up.
	const validImage = imageError(image) === null ? image : "";
	const derivedFrom = kind === "image" ? validImage : source.repository;
	const suggestions = suggestedNames(derivedFrom);
	const taken = useTakenKeys(workspaceId, editedName === null ? suggestions : [editedName], store.drafts);
	const name = editedName ?? nameFromImage(derivedFrom, new Set([...taken.names, ...taken.slugs]));
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (open) return;
				clearForm();
				onClose();
			}}
		>
			<DialogContent
				title={copy.title}
				titleClassName="text-[20px] font-normal tracking-[-0.02em]"
				size="form"
				top
				finalFocus={() => !continuedRef.current}
			>
				<ImageStep
					kind={kind}
					onKind={onKind}
					repositoryBlocked={repositoryBlocked}
					placeholder={copy.placeholder}
					orgId={orgId}
					workspaceId={workspaceId}
					env={env}
					loading={loading}
					image={image}
					source={source}
					name={name}
					taken={taken}
					onImage={(next) => {
						editForm(() => ({ image: next }));
					}}
					onSource={(patch) => {
						editForm((current) => ({ source: { ...current.source, ...patch } }));
					}}
					onName={(next) => {
						editForm(() => ({ editedName: next }));
					}}
					onContinue={() => {
						const id = crypto.randomUUID();
						const base = {
							id,
							image: kind === "image" ? image.trim() : "",
							name: name.trim(),
							slug: slugOf(name),
							createdMs: Date.now(),
						};
						const draft: ImageDraft = { ...base, type, edits: kind === "image" ? {} : { source } };
						if (store.create(draft)) {
							clearForm();
							continuedRef.current = true;
							onCreated(id);
						} else toast.error("Couldn't save the draft in this browser");
					}}
				/>
			</DialogContent>
		</Dialog>
	);
}

function ImageStep({
	kind,
	onKind,
	repositoryBlocked,
	placeholder,
	orgId,
	workspaceId,
	env,
	loading,
	image,
	source,
	name,
	taken,
	onImage,
	onSource,
	onName,
	onContinue,
}: {
	kind: ServiceKind;
	onKind: (kind: ServiceKind) => void;
	/** Why the repository choice is off. */
	repositoryBlocked: string | null;
	placeholder: string;
	orgId: string;
	workspaceId: string;
	env: Environment | undefined;
	loading: boolean;
	image: string;
	source: SourceForm;
	name: string;
	taken: TakenKeys;
	onImage: (image: string) => void;
	onSource: (patch: Partial<SourceForm>) => void;
	onName: (name: string) => void;
	onContinue: () => void;
}) {
	const scopes = useMyScopes();
	const [edited, setEdited] = useState(false);
	const fromImage = kind === "image";
	const imageErr = fromImage ? imageError(image) : null;
	const pathErrors = { ...sourceErrors(source), repository: null, branch: null };
	const error = fromImage ? imageErr : firstSourceError(sourceErrors(source));
	const imageTyped = edited && image.trim() !== "";
	const shown = imageTyped && imageErr !== null ? "Use registry/repository:tag or an @sha256 digest." : null;
	const nameErr = nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs) ?? taken.problem;

	const waiting = scopes.isLoading || loading;
	const ready = !waiting && taken.ready && error === null && nameErr === null;
	const notice = waiting ? null : blockedNotice(scopes.holds(orgId, workspaceId, Scope.WRITE), env !== undefined);
	if (notice !== null) {
		return (
			<>
				<DialogBody>
					<EmptyState title={notice.title}>{notice.body}</EmptyState>
				</DialogBody>
				<DialogFooter>
					<DialogClose render={<Button type="button" variant="outline" />}>Close</DialogClose>
				</DialogFooter>
			</>
		);
	}
	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				if (ready) onContinue();
			}}
		>
			<DialogBody>
				<SegmentedChoice
					label="Source"
					options={kindOptions(repositoryBlocked)}
					value={kind}
					onChange={(next) => {
						onKind(next === "repository" ? "repository" : "image");
					}}
				/>
				{repositoryBlocked !== null && <p className="m-0 text-[12.5px] text-fg3">{repositoryBlocked}</p>}
				{fromImage && (
					<Field label="Container image" hint="A public image. Private registries aren't supported yet." error={shown}>
						<Input
							autoFocus
							value={image}
							className="h-9 font-mono"
							placeholder={placeholder}
							autoComplete="off"
							spellCheck={false}
							aria-invalid={shown !== null}
							onChange={(e) => {
								setEdited(true);
								onImage(e.target.value);
							}}
						/>
					</Field>
				)}
				{!fromImage && (
					<SourceFields
						orgId={orgId}
						workspaceId={workspaceId}
						value={source}
						errors={pathErrors}
						onChange={onSource}
					/>
				)}
				{error === null && (
					<Field label="Name" error={nameErr}>
						<Input
							value={name}
							className="h-9"
							autoComplete="off"
							aria-invalid={nameErr !== null}
							onChange={(e) => {
								onName(e.target.value);
							}}
						/>
					</Field>
				)}
			</DialogBody>
			<DialogFooter>
				<DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
				<Button type="submit" disabled={!ready}>
					Continue
				</Button>
			</DialogFooter>
		</form>
	);
}

// The sheet stays mounted while closed so every open runs Base UI's starting-style transition;
// the panel inside is keyed by draft so each draft starts with fresh state.
export function DraftSheet({
	orgId,
	workspaceId,
	env,
	draftId,
}: {
	orgId: string;
	workspaceId: string;
	env: Environment;
	draftId: string | null;
}) {
	const [, setDraftParam] = useQueryState(DRAFT_PARAM);
	const open = draftId !== null;
	const heldId = useHeldWhileClosed(draftId, open);
	const close = () => {
		void setDraftParam(null);
	};
	return (
		<Sheet
			open={open}
			onOpenChange={(next) => {
				if (!next) close();
			}}
		>
			<SheetContent size="wide" className="data-[side=right]:w-[min(560px,calc(100vw-16px))]">
				{heldId !== null && (
					<DraftPanel
						key={heldId}
						orgId={orgId}
						workspaceId={workspaceId}
						env={env}
						draftId={heldId}
						open={open}
						close={close}
					/>
				)}
			</SheetContent>
		</Sheet>
	);
}

function DraftPanel({
	orgId,
	workspaceId,
	env,
	draftId,
	open,
	close,
}: {
	orgId: string;
	workspaceId: string;
	env: Environment;
	draftId: string;
	open: boolean;
	close: () => void;
}) {
	const store = useDrafts(orgId, workspaceId, env.id);
	const configQuery = useRpcQuery(getConfig, {});
	const regionsQuery = useRpcQuery(
		listRegions,
		{ environmentId: env.id },
		{ refetchInterval: open ? REGION_POLL_MS : false, refetchOnWindowFocus: open },
	);
	const domainsQuery = useRpcQuery(listAppDomains, { environmentId: env.id });
	const draft = store.drafts.find((d) => d.id === draftId);
	const taken = useTakenKeys(workspaceId, draft === undefined ? [] : [draft.name]);
	const deployment = useDraftDeploy(workspaceId, env, {
		noun: draft?.type === "job" ? "job" : "service",
		onRetain:
			draft?.type === "job"
				? (job) => {
						const saved = store.setRetained(draft.id, job);
						persist(saved);
						setUnsavedJob(saved ? undefined : job);
					}
				: undefined,
		resumed: draft === undefined || isStorageDraft(draft) ? undefined : draft.progress,
		onProgress: (progress) => store.setProgress(draftId, progress),
		lockName: `${draftsKey(orgId, workspaceId, env.id)}:${draftId}`,
		readVolume: () => store.savedVolume(draftId),
		onVolume: (id, region) => {
			if (draft === undefined || isStorageDraft(draft)) return;
			const edits = { volume: { ...draft.edits.volume, id, region } };
			persist(draft.type === "job" ? store.editJob(draft.id, edits) : store.edit(draft.id, edits));
		},
		readProgress: () => store.savedProgress(draftId),
	});
	// Holds the retained job when browser storage refuses it.
	const [unsavedJob, setUnsavedJob] = useState<RetainedJob>();
	const retained = draft?.type === "job" ? (draft.retained ?? unsavedJob) : undefined;
	const createdId = deployment.created ? deployment.resourceId : retained?.resourceId;
	// Once the service exists its address is the one it stores, whatever the regions now serve.
	const stored = useRpcQuery(
		getResource,
		{ key: { case: "resourceId", value: createdId ?? "" } },
		{ enabled: createdId !== undefined },
	);
	// A resource deleted since an earlier attempt reads as not found; the next attempt creates it again.
	const gone = stored.error instanceof ConnectError && stored.error.code === Code.NotFound;
	const serviceGone = deployment.created && gone;
	const retainedJob = gone ? undefined : retained;
	const locked = deployment.created || retainedJob !== undefined;
	const storedDomain = stored.data?.resource?.domains.find((domain) => domain.environmentId === env.id);
	const navigate = useNavigate();
	const [tried, setTried] = useState(false);
	const [commandOpen, setCommandOpen] = useState(false);
	const [discarding, setDiscarding] = useState(false);
	const [saveFailed, setSaveFailed] = useState(false);
	const [nameText, setNameText] = useState<string | null>(null);

	// Only a service has a domain.
	const loads = [
		{ query: configQuery, what: "the service defaults", rpc: getConfig },
		{ query: regionsQuery, what: "the regions", rpc: listRegions },
		...(draft?.type === "service" ? [{ query: domainsQuery, what: "the domains", rpc: listAppDomains }] : []),
	];
	const failedLoad = loads.find((load) => failedRead(load.query));
	const loadError = useHeldReads(loads.map((load) => load.query));
	const config = configQuery.data;
	const defaults = config?.serviceDefaults;
	const persist = (saved: boolean) => {
		if (!saved && !saveFailed) toast.error("Couldn't save changes to this draft");
		setSaveFailed(!saved);
	};
	const header = (
		<SheetHeader>
			<div className="flex min-w-0 flex-1 flex-col gap-1.5">
				<div className="flex min-w-0 items-center gap-2.5">
					{draft !== undefined && <TypeChip type={draft.type} />}
					{draft === undefined ? (
						<SheetTitle className="truncate text-[22px] font-normal tracking-[-0.02em]">Draft</SheetTitle>
					) : (
						<SheetTitle className="m-0 flex min-w-0 text-[22px] font-normal tracking-[-0.02em]">
							<InlineInput
								aria-label="Name"
								disabled={locked}
								value={nameText ?? draft.name}
								size={Math.max(6, (nameText ?? draft.name).length + 1)}
								maxLength={MAX_NAME_LENGTH}
								autoComplete="off"
								spellCheck={false}
								className="-my-0.5 -ml-[5px] max-w-full min-w-[6ch] rounded-[5px] px-[5px] py-px field-sizing-content focus:shadow-[inset_0_0_0_1px_var(--line)]"
								onChange={(e) => {
									setNameText(e.target.value);
									if (
										nameError(e.target.value, NO_NAMES) === null &&
										derivedSlugError(e.target.value, NO_NAMES) === null
									) {
										persist(store.setName(draft.id, e.target.value));
									}
								}}
								onBlur={() => {
									setNameText(null);
									if (draft.name !== draft.name.trim()) persist(store.setName(draft.id, draft.name.trim()));
								}}
							/>
						</SheetTitle>
					)}
					<span className="flex shrink-0 items-center gap-2 text-[13.5px] text-fg2">
						<StatusGlyph glyph="draft" className="size-[18px] motion-safe:animate-[spin_2.6s_linear_infinite]" />
						Draft
					</span>
				</div>
				{draft !== undefined && draft.type !== "database" && (
					<InlineInput
						aria-label="Description"
						disabled={locked}
						placeholder="Add a description"
						value={draft.edits.description ?? ""}
						autoComplete="off"
						wrapperClassName="flex-1"
						className="-mt-0.5 -ml-1 h-[22px] w-full rounded-[4px] px-1 text-[13.5px] text-fg2 placeholder:text-fg4 focus:text-foreground"
						onChange={(e) => {
							deployment.clearError();
							persist(store.setDescription(draft.id, e.target.value));
						}}
					/>
				)}
			</div>
		</SheetHeader>
	);
	const body = (() => {
		if (loadError !== null) {
			return (
				<SheetBody>
					<ErrorState
						error={loadError}
						what={failedLoad?.what ?? "the form"}
						rpc={failedLoad?.rpc ?? getConfig}
						onRetry={async () =>
							await Promise.all(
								loads.filter((load) => failedRead(load.query)).map(async (load) => await load.query.refetch()),
							)
						}
					/>
				</SheetBody>
			);
		}
		if (config === undefined || defaults === undefined || regionsQuery.data === undefined) {
			return (
				<SheetBody role="status" aria-label="Loading draft">
					{Array.from({ length: SKELETON_ROWS }, (_, i) => (
						<Skeleton key={i} className="h-14 w-full" />
					))}
				</SheetBody>
			);
		}
		if (draft === undefined) {
			if (!open) return <SheetBody />;
			return (
				<SheetBody>
					<EmptyState title="Draft not found" />
				</SheetBody>
			);
		}
		if (isStorageDraft(draft)) {
			const shared = {
				workspaceId,
				env,
				regions: regionsQuery.data.regions,
				defaultRegion: config.defaultRegion,
				holder: taken.holder(draft),
				onCreated: (resourceId: string) => {
					store.discard(draft.id);
					toast.success(withCode`Created ${draft.name}`);
					void navigate(resourcePath(orgId, workspaceId, resourceId, { env: env.slug }));
				},
				onDiscard: () => {
					setDiscarding(true);
				},
			};
			if (draft.type === "bucket")
				return (
					<BucketForm
						{...shared}
						draft={draft}
						onEdit={(edits) => {
							persist(store.editBucket(draft.id, edits));
						}}
					/>
				);
			return (
				<DatabaseForm
					{...shared}
					draft={draft}
					engines={config.databases}
					onEdit={(edits) => {
						persist(store.editDatabase(draft.id, edits));
					}}
				/>
			);
		}
		if (draft.type === "job") {
			if (config.jobDefaults === undefined) return null;
			return (
				<JobForm
					orgId={orgId}
					env={env}
					draft={draft}
					retained={retainedJob}
					deployment={deployment}
					resourceHref={
						createdId === undefined || gone ? undefined : resourcePath(orgId, workspaceId, createdId, { env: env.slug })
					}
					defaults={config.jobDefaults}
					sizes={sizeOptions(config.sizeLimits)}
					regions={regionsQuery.data.regions}
					defaultRegion={config.defaultRegion}
					holder={taken.holder(draft)}
					namesReady={taken.ready}
					namesProblem={taken.problem}
					onImage={(image) => {
						deployment.clearError();
						if (!store.setImage(draft.id, image)) toast.error("Couldn't save changes to this draft");
					}}
					onEdit={(edits) => {
						deployment.clearError();
						persist(store.editJob(draft.id, edits));
					}}
					onDeployed={(resourceId) => {
						store.discard(draft.id);
						void navigate(resourcePath(orgId, workspaceId, resourceId, { env: env.slug }));
					}}
					onDiscard={() => {
						setDiscarding(true);
					}}
				/>
			);
		}
		return (
			<ServiceForm
				orgId={orgId}
				env={env}
				regions={regionsQuery.data.regions}
				defaultRegion={config.defaultRegion}
				appDomains={domainsQuery.data?.appDomains ?? []}
				domainsUnknown={domainsQuery.data === undefined}
				storedDomain={storedDomain}
				serviceGone={serviceGone}
				addressLoading={deployment.created && stored.isPending}
				addressError={deployment.created && stored.isError && !serviceGone ? stored.error : null}
				draft={draft}
				defaults={defaults}
				sizes={sizeOptions(config.sizeLimits)}
				deployment={deployment}
				resourceHref={
					deployment.resourceId === undefined
						? undefined
						: resourcePath(orgId, workspaceId, deployment.resourceId, { env: env.slug })
				}
				tried={tried}
				commandOpen={commandOpen}
				holder={taken.holder(draft)}
				onTry={() => {
					setTried(true);
				}}
				onCommandOpen={setCommandOpen}
				onImage={(image) => {
					deployment.clearError();
					if (!store.setImage(draft.id, image)) toast.error("Couldn't save changes to this draft");
				}}
				onEdit={(edits) => {
					deployment.clearError();
					persist(store.edit(draft.id, edits));
				}}
				onDeployed={(resourceId) => {
					store.discard(draft.id);
					void navigate(resourcePath(orgId, workspaceId, resourceId, { env: env.slug }));
				}}
				onDiscard={() => {
					setDiscarding(true);
				}}
			/>
		);
	})();
	return (
		<>
			{header}
			{body}
			{draft !== undefined && (
				<DiscardDraftDialog
					name={draft.name}
					open={discarding}
					onDiscard={() => {
						store.discard(draft.id);
						close();
					}}
					onClose={() => {
						setDiscarding(false);
					}}
				/>
			)}
		</>
	);
}

function defaultHealth(defaults: DefaultServiceConfig): HealthForm {
	const hc = defaults.healthCheck;
	const num = (n: number | undefined) => (n === undefined || n === 0 ? "" : n.toString());
	return {
		enabled: false,
		path: hc?.path ?? "",
		interval: num(hc?.intervalSeconds),
		timeout: num(hc?.timeoutSeconds),
		failAfter: num(hc?.failureThreshold),
	};
}

function ServiceForm({
	orgId,
	env,
	draft,
	defaults,
	sizes,
	regions,
	defaultRegion,
	appDomains,
	domainsUnknown,
	storedDomain,
	serviceGone,
	addressLoading,
	addressError,
	deployment,
	resourceHref,
	tried,
	commandOpen,
	holder,
	onTry,
	onCommandOpen,
	onImage,
	onEdit,
	onDeployed,
	onDiscard,
}: {
	orgId: string;
	env: Environment;
	draft: ServiceDraft;
	defaults: DefaultServiceConfig;
	sizes: SizeOptions;
	regions: RegionInfo[];
	defaultRegion: string;
	appDomains: AppDomain[];
	/** The app domain list has not loaded, so no domain is known to be missing. */
	domainsUnknown: boolean;
	/** The address the created service stores. */
	storedDomain: ResourceDomain | undefined;
	/** The created service's address is still being read. */
	addressLoading: boolean;
	/** The service of an earlier attempt no longer exists. */
	serviceGone: boolean;
	/** Why the created service's address could not be read. */
	addressError: Error | null;
	deployment: ReturnType<typeof useDraftDeploy>;
	resourceHref: string | undefined;
	tried: boolean;
	commandOpen: boolean;
	holder: string | null;
	onTry: () => void;
	onCommandOpen: (open: boolean) => void;
	onImage: (image: string) => void;
	onEdit: (edits: DraftEdits) => void;
	onDeployed: (resourceId: string) => void;
	onDiscard: () => void;
}) {
	const { edits, image, name, slug } = draft;
	const {
		deployError,
		deploy,
		isPending,
		resourceId,
		created,
		retrying: redeploying,
		sourceLocked,
		requestLocked,
	} = deployment;
	// A service from a repository whose deployment failed can be deployed again; any other created service is done.
	const finished = resourceId !== undefined && !created;
	const [scalingOpen, setScalingOpen] = useState(false);
	const [sizeOpen, setSizeOpen] = useState(false);
	const [varsOpen, setVarsOpen] = useState(false);

	const chosen = draftRegions(draft, defaultRegion);
	// A volume holds the service to one replica in one region.
	const selected = edits.volume === undefined ? chosen : chosen.slice(0, 1);
	const volume = useDraftVolume(
		env.workspaceId,
		"service",
		{ name: draft.name, slug },
		edits.volume,
		selected[0],
		regions,
	);
	const volumeInvalid = (volume?.problem ?? null) !== null;
	const [volumeOpen, setVolumeOpen] = useState(false);
	const regionNames = [...new Set([...regions.map((region) => region.region), ...selected])];
	const size = serviceSizing(draft, defaults);
	const served = servedDomains(appDomains, selected);
	const imageCheck = useImageCheck(env.workspaceId, image);
	const chosenPort = edits.port ?? draft.progress?.port;
	const portOpen = chosenPort === undefined;
	const dockerfile = useExposedPort(env.workspaceId, portOpen ? edits.source : undefined);
	const portSource = edits.source === undefined ? "image" : "Dockerfile";
	const exposed =
		edits.source === undefined ? { reading: imageCheck.checking, port: imageCheck.defaults?.port ?? 0 } : dockerfile;
	const autofilledPort = portOpen && exposed.port > 0 ? exposed.port.toString() : undefined;
	const [openedWithPort] = useState(autofilledPort);
	const portIsNew = autofilledPort !== undefined && autofilledPort !== openedWithPort;
	const readingPort = portOpen && exposed.reading;
	const form: NewResourceForm = {
		image,
		source: edits.source,
		name,
		slug,
		description: edits.description ?? "",
		regions: selected,
		cpu: size.cpu,
		memory: size.memory,
		replicas: volume === undefined ? size.replicas : 1,
		maxReplicas: volume === undefined ? size.maxReplicas : 1,
		cpuTarget: size.cpuTarget,
		isPublic: draftIsPublic(draft),
		...address(created && !serviceGone, storedDomain, edits, slug, served),
		port: chosenPort ?? autofilledPort ?? "",
		vars: edits.vars ?? [],
		health: edits.health ?? defaultHealth(defaults),
		command: edits.command ?? [],
		args: edits.args ?? [],
	};
	const mayUseRailpack = edits.source !== undefined && sourceDockerfile(edits.source) === undefined;
	// A service from a repository that an attempt created owns the address it reserved.
	const own = created ? [`${form.subdomain}.${form.appDomain}`] : [];
	const check = useDomainAvailability(form.isPublic ? form.subdomain : "", form.appDomain, own);
	const errors = validateForm(form, check.state, sizes.replicas?.max ?? Number.POSITIVE_INFINITY);
	const [sourceOpen, setSourceOpen] = useState(errors.source !== null);
	const shown = (e: ReactNode, field: keyof NewResourceForm): ReactNode => (tried || field in edits ? e : null);
	const apiError = (field: ApiField) => (deployError?.field?.field === field ? deployError.field.message : null);
	const subdomainError =
		domainsUnknown || check.state !== "empty"
			? null
			: form.subdomain === ""
				? shown(errors.subdomain, "subdomain")
				: errors.subdomain;
	const set = onEdit;
	const setHealth = (patch: Partial<HealthForm>) => {
		set({ health: { ...form.health, ...patch } });
	};
	const addressHeld = addressLoading || addressError !== null;
	const deployHeld = isPending || finished || addressHeld || readingPort;
	const blocker = firstError(errors);
	const footerBlocker = firstError({ ...errors, image: null });

	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				onTry();
				if (errors.source !== null) setSourceOpen(true);
				if (errors.scaling !== null) setScalingOpen(true);
				if (errors.env !== null) setVarsOpen(true);
				if (errors.command !== null) onCommandOpen(true);
				if (volumeInvalid) {
					setVolumeOpen(true);
					return;
				}
				if (blocker !== null || deployHeld) return;
				void deploy(servicePlan(env.workspaceId, env, form, defaults, volume?.plan(selected[0] ?? ""))).then(
					({ error, resourceId: createdResourceId }) => {
						if (error === null && createdResourceId !== undefined) {
							onDeployed(createdResourceId);
							return;
						}
						const field = error?.field?.field;
						if (error?.atSource === true) setSourceOpen(true);
						if (field !== undefined && COMMAND_FIELDS.has(field)) onCommandOpen(true);
						if (field === "replicas") setScalingOpen(true);
						if (field === "cpu" || field === "memory") setSizeOpen(true);
					},
				);
			}}
		>
			<SheetBody className="gap-0 py-0 [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0">
				{holder !== null && resourceId === undefined && !isPending && (
					<div>
						<Notice>
							{`${holder} already uses this name or slug in this workspace. Deploying this draft will fail; discard it and start again with another name.`}
						</Notice>
					</div>
				)}
				<DraftSourceSection
					orgId={orgId}
					workspaceId={env.workspaceId}
					source={edits.source}
					errors={tried && edits.source !== undefined ? sourceErrors(edits.source) : undefined}
					sourceDisabled={isPending || sourceLocked}
					open={sourceOpen}
					onOpenChange={setSourceOpen}
					onSource={(source) => {
						set({ source });
					}}
					image={image}
					imageError={errors.image ?? apiError("image") ?? imageCheck.error}
					checkingImage={imageCheck.checking}
					onImage={onImage}
				/>
				{/* Regions, variables and the command stay editable between attempts; the rest locks once the service exists. */}
				<div inert={isPending}>
					<DrawerSection title="Regions">
						{regionNames.length === 0 ? (
							<span className="text-[13px] text-fg3">No cluster serves {env.name} yet.</span>
						) : (
							<RegionCards
								aria-label="Regions"
								value={selected}
								onValueChange={(next: string[]) => {
									// With a volume, picking a region moves the service there.
									const added = next.filter((region) => !selected.includes(region));
									if (volume === undefined) {
										if (next.length > 0) set({ regions: next });
									} else if (added.length > 0) set({ regions: added });
								}}
							>
								{regionNames.map((regionName) => {
									const region = regions.find((info) => info.region === regionName);
									const last = selected.includes(regionName) && selected.length === 1;
									return (
										<RegionCard
											key={regionName}
											name={regionName}
											value={regionName}
											health={region}
											configured={selected.includes(regionName)}
											aria-disabled={last || undefined}
											title={last ? "A resource needs at least one region" : undefined}
										/>
									);
								})}
							</RegionCards>
						)}
						{shown(errors.regions, "regions") !== null && (
							<span className="text-[12.5px] text-bad-fg">{errors.regions}</span>
						)}
					</DrawerSection>
				</div>
				<div inert={created} className={SECTION_GROUP_CLASS}>
					<DrawerSection
						title="Networking"
						actions={
							<ToggleGroup
								variant="segmented"
								aria-label="Networking"
								value={[form.isPublic ? NETWORK_PUBLIC : NETWORK_INTERNAL]}
								onValueChange={(v: string[]) => {
									if (v.length > 0) set({ isPublic: v.includes(NETWORK_PUBLIC) });
								}}
							>
								<ToggleGroupItem value={NETWORK_INTERNAL}>Internal</ToggleGroupItem>
								<ToggleGroupItem value={NETWORK_PUBLIC}>Public</ToggleGroupItem>
							</ToggleGroup>
						}
					>
						<span className="-mt-1 text-[12.5px] text-fg3">
							{form.isPublic ? (
								"Gets an HTTPS address on an app domain."
							) : readingPort ? (
								"With a port, it gets an address inside the workspace."
							) : form.port === "" ? (
								"Without a port, this runs as a worker with no internal address."
							) : (
								<>
									Reachable at <InlineCode>{`http://${slug}`}</InlineCode> inside the workspace in{" "}
									<InlineCode>{env.name}</InlineCode>.
									{autofilledPort !== undefined && " Clear the port to run a worker, which has no address."}
								</>
							)}
						</span>
						{dockerfile.failed && (
							<span className="text-[12.5px] text-fg3">Couldn&apos;t read the port from the Dockerfile.</span>
						)}
						<div
							className={cn(
								"grid grid-cols-1 items-start gap-x-4 gap-y-3",
								form.isPublic && "sm:grid-cols-[minmax(0,1fr)_126px]",
							)}
						>
							{form.isPublic && (
								<div className="flex min-w-0 flex-col gap-1.5">
									<span className="text-[13px] font-medium">Address</span>
									{addressLoading ? (
										<Skeleton className="h-9 w-full" />
									) : (
										<AppDomainInput
											subdomain={form.subdomain}
											appDomain={form.appDomain}
											options={appDomains.filter(
												(d) => d.domain === storedDomain?.appDomain || served.includes(d.domain),
											)}
											regions={regions}
											check={check}
											placeholder={name}
											onSubdomainChange={(subdomain) => {
												set({ subdomain });
											}}
											onAppDomainChange={(appDomain) => {
												set({ appDomain });
											}}
										/>
									)}
									{subdomainError !== null && <span className="text-[12.5px] text-bad-fg">{subdomainError}</span>}
								</div>
							)}
							<Field
								label="Port"
								aside={
									<Popover>
										<PopoverTrigger
											openOnHover
											render={
												<Button
													type="button"
													variant="ghost"
													size="icon-xs"
													className="size-4"
													aria-label="About the container port"
												/>
											}
										>
											<InfoIcon className="size-3.5" />
										</PopoverTrigger>
										<PopoverContent side="top" align="start" aria-label="Container port" className="w-64 text-[12.5px]">
											The port your application listens on inside the container. Loco fills it in when the image or
											Dockerfile declares one with <InlineCode>EXPOSE</InlineCode>.
										</PopoverContent>
									</Popover>
								}
								hint={autofilledPort !== undefined ? `From the ${portSource}` : undefined}
								error={shown(errors.port, "port") ?? apiError("port")}
								className="w-[126px] max-w-full [&>span]:items-center [&>span]:justify-start [&>span]:gap-1.5"
							>
								<div className="relative">
									<Input
										value={form.port}
										inputMode="numeric"
										className="font-mono"
										aria-invalid={shown(errors.port, "port") !== null || apiError("port") !== null}
										onChange={(e) => {
											set({ port: e.target.value.replace(NON_DIGITS_RE, "") });
										}}
									/>
									{portIsNew && (
										<span
											key={autofilledPort}
											aria-hidden
											className="pointer-events-none absolute inset-0 rounded-control border border-info opacity-0 motion-safe:animate-[border-fade_1.2s_ease-out]"
										/>
									)}
								</div>
							</Field>
						</div>
					</DrawerSection>

					<CollapsibleRow
						title="Scaling"
						summary={
							autoscales(form)
								? `Autoscaling, ${form.replicas.toString()} to ${form.maxReplicas.toString()} replicas per region`
								: `${form.replicas.toString()} ${form.replicas === 1 ? "replica" : "replicas"} per region`
						}
						open={scalingOpen}
						onOpenChange={setScalingOpen}
					>
						{volume !== undefined && <Notice tone="lock">One replica while a volume is attached.</Notice>}
						<div inert={volume !== undefined} className="flex flex-col gap-3">
							<AutoscalingSwitch
								value={form}
								replicaRange={sizes.replicas}
								onChange={set}
								className="w-full justify-between"
							/>
							<ScalingFields
								value={form}
								replicaRange={sizes.replicas}
								onChange={set}
								error={errors.scaling ?? apiError("replicas")}
								inDrawer
							/>
						</div>
					</CollapsibleRow>

					<CollapsibleRow
						title="Size per replica"
						summary={`${stepLabel(sizes.cpu, form.cpu)}, ${stepLabel(sizes.memory, form.memory)}`}
						open={sizeOpen}
						onOpenChange={setSizeOpen}
					>
						<span className="flex items-center gap-1.5 text-[12.5px] text-fg3">
							Cost <SoonTag />
						</span>
						<div className="flex flex-col gap-3">
							<Field label="CPU" aside={<SliderValue text={stepLabel(sizes.cpu, form.cpu)} />} error={apiError("cpu")}>
								<StepSlider
									label="CPU"
									options={sizes.cpu}
									value={form.cpu}
									onChange={(cpu) => {
										set({ cpu });
									}}
								/>
							</Field>
							<Field
								label="Memory"
								aside={<SliderValue text={stepLabel(sizes.memory, form.memory)} />}
								error={apiError("memory")}
							>
								<StepSlider
									label="Memory"
									options={sizes.memory}
									value={form.memory}
									onChange={(memory) => {
										set({ memory });
									}}
								/>
							</Field>
						</div>
					</CollapsibleRow>
					<VolumeDraftSection
						noun="service"
						volume={volume}
						open={volumeOpen}
						tried={tried}
						onOpenChange={setVolumeOpen}
						onChange={(next) => {
							set({ volume: next });
						}}
					/>
				</div>
				<div inert={isPending || requestLocked} className={SECTION_GROUP_CLASS}>
					<EnvSection
						env={env}
						open={varsOpen}
						onOpenChange={setVarsOpen}
						rows={form.vars}
						onChange={(vars) => {
							set({ vars });
						}}
					/>

					<CommandSection
						value={form}
						railpack={mayUseRailpack}
						open={commandOpen}
						apiError={apiError}
						formError={errors.command}
						onOpenChange={onCommandOpen}
						onChange={set}
					/>
				</div>
				<div inert={created} className={SECTION_GROUP_CLASS}>
					<HealthSection
						health={form.health}
						apiError={apiError}
						pathError={errors.healthPath}
						timeoutError={errors.healthTimeout}
						onChange={setHealth}
					/>
				</div>
			</SheetBody>
			<SheetFooter className="flex-wrap items-center">
				<span className="flex min-w-0 flex-1 flex-col gap-0.5 text-[12.5px] text-fg3 max-sm:basis-full">
					<span>
						To <InlineCode>{env.slug}</InlineCode>
					</span>
					{readingPort && <span role="status">{`Reading the port from the ${portSource}…`}</span>}
					<FooterError
						message={
							(resourceId === undefined && tried ? footerBlocker : null) ??
							addressErrorText(addressError) ??
							deployErrorText(deployError)
						}
					/>
				</span>
				<Button type="button" variant="destructive-outline" disabled={isPending} onClick={onDiscard}>
					Discard draft
				</Button>
				{resourceHref !== undefined && (
					<Button variant="outline" nativeButton={false} render={<Link to={resourceHref} />}>
						Open resource
					</Button>
				)}
				<Button type="submit" className="max-w-full" disabled={deployHeld}>
					{(isPending || addressLoading || readingPort) && <Spinner aria-hidden />}
					<span className="truncate">{redeploying ? "Retry deployment" : `Deploy ${name}`}</span>
				</Button>
			</SheetFooter>
		</form>
	);
}

/**
 * The address a service form shows. A created service keeps the address it stored, whatever the regions
 * now serve; before that the draft's choice among the app domains every selected region serves.
 */
function address(
	created: boolean,
	stored: ResourceDomain | undefined,
	edits: DraftEdits,
	slug: string,
	served: string[],
) {
	const subdomain = stored?.subdomainLabel ?? edits.subdomain ?? slug;
	if (created) return { subdomain, appDomain: stored?.appDomain ?? edits.appDomain ?? "" };
	return { subdomain, appDomain: served.find((d) => d === edits.appDomain) ?? served[0] ?? "" };
}

function addressErrorText(error: Error | null): string | null {
	return error === null ? null : "Couldn't read the service's address.";
}

function HealthSection({
	health,
	apiError,
	pathError,
	timeoutError,
	onChange,
}: {
	health: HealthForm;
	apiError: (field: ApiField) => string | null;
	pathError: string | null;
	timeoutError: string | null;
	onChange: (patch: Partial<HealthForm>) => void;
}) {
	const numeric = (label: string, field: "interval" | "timeout" | "failAfter") => {
		const error = (field === "timeout" ? timeoutError : null) ?? apiError(field);
		return (
			<Field label={label} error={error}>
				<Input
					value={health[field]}
					inputMode="numeric"
					className="font-mono"
					aria-invalid={error !== null}
					onChange={(e) => {
						onChange({ [field]: e.target.value.replace(NON_DIGITS_RE, "") });
					}}
				/>
			</Field>
		);
	};
	return (
		<DrawerSection
			title="Health check"
			actions={
				<Switch
					aria-label="Health check"
					checked={health.enabled}
					onCheckedChange={(enabled) => {
						onChange({ enabled, path: health.path === "" ? "/healthz" : health.path });
					}}
				/>
			}
		>
			<span className="-mt-1 text-[12.5px] text-fg3">
				Optional. Without one, Loco waits for the service port to accept connections.
			</span>
			{health.enabled && (
				<div className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-3">
					<Field
						label="Path"
						className="col-span-full"
						error={pathError ?? apiError("path")}
						hint="Loco waits for this path to return 2xx before sending traffic."
					>
						<Input
							value={health.path}
							className="font-mono"
							placeholder="/healthz"
							aria-invalid={(pathError ?? apiError("path")) !== null}
							onChange={(e) => {
								onChange({ path: e.target.value });
							}}
						/>
					</Field>
					{numeric("Interval, sec", "interval")}
					{numeric("Timeout, sec", "timeout")}
					{numeric("Fail after, checks", "failAfter")}
				</div>
			)}
		</DrawerSection>
	);
}
