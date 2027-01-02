import type { DatabaseEngine } from "@gen/loco/database/v1/database_pb";
import type { FailedDeploy } from "@/lib/first-deploy";
import type { SourceForm, SourceProgress } from "@/lib/github-source";
import type { JobSettings } from "@/lib/job-form";
import type { EnvRow, NewResourceForm } from "@/lib/new-resource";
import type { RuleDraft } from "@/lib/bucket-expiry";
import { imageName } from "@/lib/image";
import { slug } from "@/lib/slug";
import { suggestedVolumeRegion } from "@/lib/volume";
import { RegionAvailability, type RegionInfo } from "@gen/loco/resource/v1/resource_pb";

export type DraftEdits = Partial<Omit<NewResourceForm, "image" | "name" | "slug">> & {
	volume?: DraftVolume | undefined;
};

export interface BucketEdits {
	description?: string;
	region?: string;
	rules?: RuleDraft[];
}

export type JobEdits = Partial<JobSettings> & {
	volume?: DraftVolume | undefined;
	description?: string;
	vars?: EnvRow[];
	source?: SourceForm | undefined;
};

export type JobDefaults = Pick<JobSettings, "cpu" | "memory"> & { retries: number; timeoutSeconds: number };

/** A job a deploy attempt created and did not finish. */
export interface RetainedJob {
	resourceId: string;
	failure: Exclude<FailedDeploy, "removed">;
}

interface DraftBase {
	id: string;
	name: string;
	slug: string;
	createdMs: number;
}

interface ImageDraftBase extends DraftBase {
	/** Empty when the draft builds from a repository. */
	image: string;
	/** The steps of a deploy from a repository that already ran, so a reload can carry on after them. */
	progress?: SourceProgress;
}

/** The volume a service or job draft creates and mounts, as typed. */
export interface DraftVolume {
	/** Set once a deploy of the draft created the volume, with the name and region it was created with. */
	id?: string;
	region?: string;
	name?: string;
	sizeGib?: string;
	path?: string;
	user?: string;
}

export interface ServiceDraft extends ImageDraftBase {
	type: "service";
	edits: DraftEdits;
}

export interface JobDraft extends ImageDraftBase {
	type: "job";
	edits: JobEdits;
	retained?: RetainedJob | undefined;
}

export interface BucketDraft extends DraftBase {
	type: "bucket";
	edits: BucketEdits;
}

export interface DatabaseEdits {
	engine?: DatabaseEngine;
	region?: string;
	/** As typed; the engine's suggested size until then. */
	sizeGib?: string;
}

export interface DatabaseDraft extends DraftBase {
	type: "database";
	edits: DatabaseEdits;
}

/** A draft of a resource that runs a container. */
export type ImageDraft = ServiceDraft | JobDraft;

/** A draft of a resource that stores data, whose image the user does not choose. */
export type StorageDraft = BucketDraft | DatabaseDraft;

export type Draft = ImageDraft | StorageDraft;

export function isStorageDraft(draft: Draft): draft is StorageDraft {
	return draft.type === "bucket" || draft.type === "database";
}

/** The group of the resource list a draft shows in: a database is a service. */
export function draftListType(draft: Draft): Exclude<Draft["type"], "database"> {
	return draft.type === "database" ? "service" : draft.type;
}

const KEY_PREFIX = "loco:drafts:v1";

export const DRAFT_NOTE = "Not deployed yet";

export function draftsKey(orgId: string, workspaceId: string, environmentId: string): string {
	return `${KEY_PREFIX}:${orgId}:${workspaceId}:${environmentId}`;
}

function isEntries(value: unknown): boolean {
	return value === undefined || (Array.isArray(value) && value.every((entry) => typeof entry === "string"));
}

/** A bucket or database, or a service or job with the image it runs. */
function hasTypeFields({ type, image }: Record<string, unknown>): boolean {
	if (type === "bucket" || type === "database") return true;
	const runsImage = type === "service" || type === "job";
	return runsImage && typeof image === "string";
}

function isDraft(value: unknown): value is Draft {
	if (typeof value !== "object" || value === null) return false;
	const d = value as Record<string, unknown>;
	return (
		typeof d["id"] === "string" &&
		hasTypeFields(d) &&
		typeof d["name"] === "string" &&
		typeof d["slug"] === "string" &&
		typeof d["createdMs"] === "number" &&
		typeof d["edits"] === "object" &&
		d["edits"] !== null &&
		isEntries((d["edits"] as Record<string, unknown>)["command"]) &&
		isEntries((d["edits"] as Record<string, unknown>)["args"])
	);
}

export function parseDrafts(value: unknown): Draft[] {
	return Array.isArray(value) ? value.filter(isDraft) : [];
}

export function addDraft(drafts: readonly Draft[], draft: Draft): Draft[] {
	return [...drafts, draft];
}

function mapDraft(drafts: readonly Draft[], id: string, change: (draft: Draft) => Draft): Draft[] {
	return drafts.map((d) => (d.id === id ? change(d) : d));
}

export function editDraft(drafts: readonly Draft[], id: string, edits: DraftEdits): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "service" ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function editBucketDraft(drafts: readonly Draft[], id: string, edits: BucketEdits): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "bucket" ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function editDatabaseDraft(drafts: readonly Draft[], id: string, edits: DatabaseEdits): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "database" ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function editJobDraft(drafts: readonly Draft[], id: string, edits: JobEdits): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "job" ? { ...d, edits: { ...d.edits, ...edits } } : d));
}

export function setDraftRetained(drafts: readonly Draft[], id: string, retained: RetainedJob | undefined): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "job" ? { ...d, retained } : d));
}

export function setDraftDescription(drafts: readonly Draft[], id: string, description: string): Draft[] {
	return mapDraft(drafts, id, (d) => (d.type === "database" ? d : { ...d, edits: { ...d.edits, description } }));
}

export function setDraftImage(drafts: readonly Draft[], id: string, image: string): Draft[] {
	return mapDraft(drafts, id, (d) => (isStorageDraft(d) ? d : { ...d, image }));
}

export function setDraftName(drafts: readonly Draft[], id: string, name: string): Draft[] {
	return mapDraft(drafts, id, (d) => ({ ...d, name, slug: slug(name) }));
}

export function setDraftProgress(drafts: readonly Draft[], id: string, progress: SourceProgress): Draft[] {
	return mapDraft(drafts, id, (d) => (isStorageDraft(d) ? d : { ...d, progress }));
}

function storedDraft(raw: string | null, id: string): ServiceDraft | JobDraft | undefined {
	if (raw === null) return undefined;
	try {
		const found = parseDrafts(JSON.parse(raw)).find((d) => d.id === id);
		return found === undefined || isStorageDraft(found) ? undefined : found;
	} catch {
		return undefined;
	}
}

/** The progress a draft has in a stored drafts value, read when an attempt starts. */
export function storedProgress(raw: string | null, id: string): SourceProgress | undefined {
	return storedDraft(raw, id)?.progress;
}

/** The volume a draft has in a stored drafts value, read when an attempt starts. */
export function storedVolume(raw: string | null, id: string): DraftVolume | undefined {
	return storedDraft(raw, id)?.edits.volume;
}

export function removeDraft(drafts: readonly Draft[], id: string): Draft[] {
	return drafts.filter((d) => d.id !== id);
}

export function draftRegions(draft: ServiceDraft | JobDraft, defaultRegion: string): string[] {
	return draft.edits.regions ?? draft.progress?.regions ?? defaultRegions(defaultRegion);
}

/** The chosen or default region of a storage draft, else none where the region list rules it out. */
export function storageRegion(
	draft: StorageDraft,
	regions: readonly RegionInfo[] | undefined,
	defaultRegion: string,
): string {
	const wanted = draft.edits.region ?? defaultRegion;
	if (regions === undefined) return wanted;
	if (draft.type !== "bucket") return suggestedVolumeRegion(regions, wanted);
	const online = regions.some((info) => info.region === wanted && info.availability !== RegionAvailability.OFFLINE);
	return online ? wanted : "";
}

/** The regions a new resource starts in: the platform's default region, if it has one. */
export function defaultRegions(defaultRegion: string): string[] {
	return defaultRegion === "" ? [] : [defaultRegion];
}

export function draftIsPublic(draft: ServiceDraft): boolean {
	return draft.edits.isPublic ?? true;
}

export interface ServiceSizing {
	cpu: string;
	memory: string;
	minReplicas: number;
	cpuTarget: number;
}

export function serviceSizing(draft: ServiceDraft, defaults: ServiceSizing) {
	const replicas = draft.edits.replicas ?? defaults.minReplicas;
	return {
		cpu: draft.edits.cpu ?? defaults.cpu,
		memory: draft.edits.memory ?? defaults.memory,
		replicas,
		maxReplicas: draft.edits.maxReplicas ?? replicas,
		cpuTarget: draft.edits.cpuTarget ?? defaults.cpuTarget,
	};
}

/** The settings a job draft deploys: its edits over the installation's defaults. */
export function jobSettings(draft: JobDraft, defaults: JobDefaults, defaultRegion: string): JobSettings {
	return {
		schedule: draft.edits.schedule ?? "",
		timeZone: draft.edits.timeZone ?? "UTC",
		regions: draftRegions(draft, defaultRegion),
		cpu: draft.edits.cpu ?? defaults.cpu,
		memory: draft.edits.memory ?? defaults.memory,
		command: draft.edits.command ?? [],
		args: draft.edits.args ?? [],
		retries: draft.edits.retries ?? defaults.retries.toString(),
		timeoutSeconds: draft.edits.timeoutSeconds ?? defaults.timeoutSeconds.toString(),
	};
}

/** A draft's replica sizing; only a service has replicas. */
export function draftSizing(draft: Draft, defaults: ServiceSizing) {
	return draft.type === "service" ? serviceSizing(draft, defaults) : undefined;
}

/** The repository a draft builds from, if it has one. */
export function draftRepository(draft: Draft): string | undefined {
	return isStorageDraft(draft) ? undefined : draft.edits.source?.repository;
}

/** What a draft deploys, for lists: its repository or its image's name; a draft of stored data has neither. */
export function draftSource(draft: Draft): string {
	if (isStorageDraft(draft)) return "";
	return draftRepository(draft) ?? imageName(draft.image);
}

/** The words a list search matches a draft on besides its name and regions. */
export function draftSearchFields(draft: Draft): string[] {
	return isStorageDraft(draft) ? [draft.type] : [draft.image, draftRepository(draft) ?? ""];
}
