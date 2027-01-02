import { equals } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { InlineCodeList, withCode } from "@/components/design/InlineCode";
import { callUnaryMethod, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { createResourceDomain, deleteResourceDomain } from "@gen/loco/domain/v1/domain-DomainService_connectquery";
import { DomainSource } from "@gen/loco/domain/v1/domain_pb";
import {
	getResource,
	getResourceEnv,
	updateResource,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	ResourceSpecSchema,
	type GetResourceEnvResponse,
	type Resource,
	type ResourceSpec,
} from "@gen/loco/resource/v1/resource_pb";
import type { DefaultServiceConfig } from "@gen/loco/config/v1/config_pb";

import { resourceConfiguration } from "@/lib/resource-regions";
import { environmentStatus } from "@/lib/resource-status";
import { getErrorMessage } from "@/lib/error-handler";
import { onePlacement } from "@/pages/volume/useAttachVolume";
import { mountOf, useVolumeSave } from "@/pages/volume/useVolumeSave";
import type { VolumeSave } from "@/pages/volume/useVolumeEditor";

import { GROUPS, ROWS, sectionId, type RowId } from "./settings-groups";
import { useKeyedDeployment } from "@/hooks/useKeyedDeployment";
import { currentSources } from "./redeploy";
import { invalidateResourceSettings } from "@/hooks/workspace-resources";
import { refreshVariables } from "./variables";

import { isDeployed, type Notice, type RegionView } from "./model";
import {
	FAILURE_POLICY_KEYS,
	REGION_MAP_KEYS,
	domainsChange,
	effectiveDraft,
	failurePolicyChanged,
	failurePolicyFrom,
	imageBuild,
	plainEnv,
	planSave,
	regionChanges,
	regionTargets,
	resolved,
	savedPaths,
	type Baseline,
	type DraftErrors,
	type SettingsDraft,
	omit,
	pinToVolume,
	variablesChanged,
} from "./settings-draft";

/** The section that shows each draft field, so a failed save names it. */
const SECTION_IDS = Object.fromEntries([
	...(Object.keys(ROWS) as RowId[]).flatMap((row) => ROWS[row].fields.map((field) => [field, sectionId(row)])),
	...Object.keys(GROUPS.general.plain ?? {}).map((field) => [field, sectionId("general")]),
]) as Partial<Record<keyof SettingsDraft, string>>;

const SPEC_KEYS = ["port", "health", "observability"] as const;

const DOMAIN_KEYS = ["isPublic", "subdomain", "appDomain"] as const;

const CONTAINER_KEYS = ["image", "command", "args"] as const;

/** The draft fields the stored run settings carry. */
const RUN_KEYS = ["added", "env", "removedEnv", ...CONTAINER_KEYS] as const;

/** What a save that rolls nothing out reports. */
export const NO_REDEPLOY = "No redeploy needed.";

function sameSpec(a: ResourceSpec | undefined, b: ResourceSpec | undefined): boolean {
	return a !== undefined && b !== undefined && equals(ResourceSpecSchema, a, b);
}

/** What a save works from, read when it starts. */
export interface SaveRequest {
	resource: Resource;
	environmentId: string;
	regions: RegionView[];
	/** What runs now; the resource updates and domains run only where it differs from the draft. */
	base: Baseline;
	/** The service defaults a region takes when nothing saved or running gives it a size. */
	defaults: DefaultServiceConfig;
	draft: SettingsDraft;
	/** What the save does about the volume. */
	volume: VolumeSave;
	/** Validates the draft against the variables and plan this save uses. */
	validate: (env: Record<string, string>, hasDeployments: boolean) => DraftErrors;
}

/**
 * Saves resource settings. The page that owns the draft holds it, so the save and its lock outlive
 * the settings tab. `onDone` gets the draft to keep, empty once everything saved.
 */
export function useSaveSettings(onDone: (next: SettingsDraft, notice: Notice) => Promise<void>) {
	const [saving, setSaving] = useState(false);
	const [saveErrors, setSaveErrors] = useState<Record<string, string>>({});
	const volumeSave = useVolumeSave();
	const update = useMutation(updateResource);
	const addDomain = useMutation(createResourceDomain);
	const removeDomain = useMutation(deleteResourceDomain);
	const deploy = useKeyedDeployment();
	const transport = useTransport();
	const queryClient = useQueryClient();

	// The API refuses stale settings with FAILED_PRECONDITION; only what moved since the page loaded it means
	// someone else saved first. Undefined for any other failure.
	const latestAfterRefusal = async (err: unknown, resource: Resource): Promise<Resource | undefined> => {
		if (!(err instanceof ConnectError) || err.code !== Code.FailedPrecondition) return undefined;
		try {
			const latest = await callUnaryMethod(transport, getResource, {
				key: { case: "resourceId", value: resource.id },
			});
			return latest.resource;
		} catch {
			return undefined;
		}
	};

	const saveAll = async ({
		resource,
		environmentId,
		regions,
		base,
		defaults,
		draft: raw,
		volume,
		validate,
	}: SaveRequest): Promise<Record<string, string>> => {
		const resourceId = resource.id;
		const configuration = resourceConfiguration(resource, environmentId);
		const domains = resource.domains.filter((domain) => domain.environmentId === environmentId);
		let draft = effectiveDraft(raw, base);
		// A volume being attached takes the run settings, regions and policy in one request.
		const attaches = draft.volume !== undefined && draft.volume !== null;
		const savesVolume = draft.volume !== undefined;
		const changedElsewhere: Notice = {
			tone: "warn",
			title: withCode`${resource.name} changed since you opened it`,
			message: "Showing its current settings with your changes on top. Check them and save again.",
		};
		const failures: string[] = [];
		const sectionErrors: Record<string, string> = {};
		const failed = (label: string, keys: readonly (keyof SettingsDraft)[], err: unknown) => {
			const message = `${label}: ${getErrorMessage(err, "failed")}`;
			failures.push(message);
			const ids = new Set(keys.filter((key) => next[key] !== undefined).map((key) => SECTION_IDS[key]));
			for (const id of ids) {
				if (id !== undefined) sectionErrors[id] = [sectionErrors[id], message].filter(Boolean).join("\n");
			}
		};
		let next = draft;
		const attempt = async (label: string, keys: readonly (keyof SettingsDraft)[], run: () => Promise<unknown>) => {
			try {
				await run();
				next = omit(next, keys);
				return true;
			} catch (err) {
				failed(label, keys, err);
				return false;
			}
		};

		const runs = regions.some(isDeployed);
		// Where nothing runs, a changed image or command saves with the stored settings, which hold the variables too.
		const containerStored = !runs && CONTAINER_KEYS.some((key) => draft[key] !== undefined);
		let current: GetResourceEnvResponse | undefined;
		if (variablesChanged(draft) || containerStored) {
			try {
				current = await callUnaryMethod(transport, getResourceEnv, { resourceId, environmentId });
			} catch (err) {
				await onDone(raw, {
					tone: "bad",
					title: withCode`Couldn't save ${resource.name}`,
					message: getErrorMessage(err, "Failed to load its variables"),
				});
				return {};
			}
		}
		// The plan this save sends is the one validated here, before anything changes.
		const deploys = planSave(regions, draft, base, plainEnv(current?.env ?? {}, draft));
		const [problem] = Object.values(validate(current?.env ?? {}, deploys.length > 0));
		if (problem !== undefined) {
			await onDone(raw, { tone: "bad", title: withCode`Couldn't save ${resource.name}`, message: problem });
			return {};
		}

		const name = draft.name?.trim();
		const renamed = name !== undefined && name !== resource.name;
		const description = draft.description?.trim();
		const described = description !== undefined && description !== (resource.description ?? "");
		if (renamed || described) {
			await attempt(
				"General",
				["name", "description"],
				async () =>
					await update.mutateAsync({
						resourceId,
						...(renamed ? { name } : {}),
						...(described ? { description } : {}),
					}),
			);
		}

		const domainChange = domainsChange(draft, base);
		let domainsSaved = true;
		if (domainChange === "add") {
			domainsSaved = await attempt(
				"Domain",
				DOMAIN_KEYS,
				async () =>
					await addDomain.mutateAsync({
						resourceId,
						environmentId,
						domain: {
							domainSource: DomainSource.APP,
							subdomain: draft.subdomain ?? "",
							appDomain: draft.appDomain ?? "",
						},
					}),
			);
		}
		if (domainChange === "remove") {
			domainsSaved = await attempt("Domains", DOMAIN_KEYS, async () => {
				for (const d of domains) await removeDomain.mutateAsync({ domainId: d.id });
			});
		}

		const { grow } = volume;
		if (grow !== undefined) {
			await attempt("Volume size", ["volumeSize"], async () => {
				await volumeSave.grow(grow, environmentId);
			});
		}

		if (draft.volume) {
			try {
				const picked = await volumeSave.create(volume, draft.volume);
				if (picked !== draft.volume) {
					draft = { ...draft, volume: picked };
					next = { ...next, volume: picked };
				}
			} catch (err) {
				failed("Volume", ["volume"], err);
				await onDone(next, {
					tone: "bad",
					title: withCode`Couldn't save ${resource.name}`,
					message: failures.join("\n"),
				});
				setSaveErrors(sectionErrors);
				return sectionErrors;
			}
		}

		const spec = configuration?.spec?.spec;
		const targets = regionTargets(
			spec?.case === "service" ? spec.value.regions : {},
			pinToVolume(draft, base, volume.attach),
			base,
			defaults,
		);
		const policy = failurePolicyChanged(draft, base) ? failurePolicyFrom(resolved(draft, base)) : undefined;
		// One request carries both, and the regions roll out with the new policy.
		if (!attaches && (targets !== undefined || policy !== undefined)) {
			const keys = [
				...(targets === undefined ? [] : REGION_MAP_KEYS),
				...(policy === undefined ? [] : FAILURE_POLICY_KEYS),
			];
			try {
				if (configuration === undefined) throw new Error(`${resource.name} is not in this environment yet.`);
				await update.mutateAsync({
					resourceId,
					environmentId,
					...(targets === undefined ? {} : { regions: { targets }, revision: configuration.revision }),
					...(policy === undefined ? {} : { failurePolicy: policy, baseFailurePolicy: configuration.failurePolicy }),
				});
				next = omit(next, keys);
			} catch (err) {
				const latest = await latestAfterRefusal(err, resource);
				const stored = latest && resourceConfiguration(latest, environmentId);
				if (stored !== undefined && stored.revision !== configuration?.revision) {
					// The spec holds the regions; with the same one, the region edits still fit.
					if (targets === undefined || sameSpec(stored.spec, configuration?.spec)) await onDone(next, changedElsewhere);
					else
						await onDone(omit(next, REGION_MAP_KEYS), {
							...changedElsewhere,
							message: "Showing its current settings. Make your region changes again, check the rest and save.",
						});
					return {};
				}
				const labels = [targets && "Regions", policy && "Deployment behavior"].filter(Boolean);
				failed(labels.join(" and "), keys, err);
			}
		}

		// Without the domain change, only the deployments the other settings change are sent.
		const sent = domainsSaved
			? deploys
			: planSave(regions, omit(draft, DOMAIN_KEYS), base, plainEnv(current?.env ?? {}, draft));
		const savedRegions: string[] = [];
		for (const planned of sent) {
			try {
				await deploy({
					resourceId,
					environmentId,
					...planned,
					saveMask: { paths: savedPaths(draft) },
					removeHealthCheck: draft.health?.form.enabled === false,
				});
				savedRegions.push(...planned.regions);
			} catch (err) {
				const latest = await latestAfterRefusal(err, resource);
				const live = latest === undefined ? [] : (environmentStatus(latest, environmentId)?.regions ?? []);
				const replaced = live.some(
					(region) => planned.regions.includes(region.region) && region.deploymentId !== planned.baseDeploymentId,
				);
				if (replaced) {
					if (current !== undefined) await refreshVariables(queryClient, resourceId, environmentId);
					await onDone(next, changedElsewhere);
					return {};
				}
				failed(planned.regions.join(", "), [...SPEC_KEYS, ...DOMAIN_KEYS, ...RUN_KEYS], err);
			}
		}
		// Variables, images, commands and the volume no deployment carries save as the stored settings, which the
		// API rolls out where something runs.
		const storesRun = sent.length === 0 && (savesVolume || variablesChanged(draft) || containerStored);
		if (storesRun) {
			const keys = [
				...RUN_KEYS,
				...(savesVolume ? (["volume"] as const) : []),
				...(attaches ? [...REGION_MAP_KEYS, ...FAILURE_POLICY_KEYS] : []),
			];
			const mount = draft.volume === undefined ? configuration?.run?.volume : mountOf(draft.volume);
			try {
				if (configuration === undefined)
					throw new Error(`${resource.name} has no settings in this environment. Reload the page and try again.`);
				let placed = {};
				if (attaches && volume.moveTo !== undefined) placed = onePlacement(configuration, volume.moveTo, draft);
				else if (attaches && targets !== undefined) placed = { regions: { targets }, revision: configuration.revision };
				await update.mutateAsync({
					resourceId,
					environmentId,
					...placed,
					...(attaches && policy !== undefined
						? { failurePolicy: policy, baseFailurePolicy: configuration.failurePolicy }
						: {}),
					runRevision: configuration.runRevision,
					run: {
						...(draft.image === undefined ? {} : { build: imageBuild(draft.image) }),
						env: current === undefined ? (configuration.run?.env ?? {}) : plainEnv(current.env, draft),
						command: draft.command ?? configuration.run?.command ?? [],
						args: draft.args ?? configuration.run?.args ?? [],
						// The API detaches a volume that `run` leaves out.
						...(mount === undefined ? {} : { volume: mount }),
					},
				});
				next = omit(next, keys);
			} catch (err) {
				const latest = await latestAfterRefusal(err, resource);
				const stored = latest && resourceConfiguration(latest, environmentId);
				const moved = attaches && stored?.revision !== configuration?.revision;
				if (stored !== undefined && (stored.runRevision !== configuration?.runRevision || moved)) {
					await onDone(next, changedElsewhere);
					return {};
				}
				const reported = volumeSave.refused(err, volume, mount?.path ?? "");
				let label = containerStored ? "Image, start command and variables" : "Variables";
				if (savesVolume) label = "Volume";
				failed(label, keys, reported);
			}
			if (savesVolume) await invalidateResourceSettings(queryClient, transport, resource.workspaceId);
		}
		// Deployment settings clear once every deployment saved; what the stored settings carry clears once they saved.
		const deployedKeys = storesRun ? SPEC_KEYS : [...SPEC_KEYS, ...RUN_KEYS];
		if (savedRegions.length === sent.flatMap((planned) => planned.regions).length) next = omit(next, deployedKeys);
		if (current !== undefined) await refreshVariables(queryClient, resourceId, environmentId);

		if (failures.length > 0) {
			await onDone(next, {
				tone: "bad",
				title: withCode`Some changes to ${resource.name} were not saved`,
				message: (
					<>
						{failures.join("\n")}
						{savedRegions.length > 0 && (
							<>
								{"\n"}Saved changes in <InlineCodeList names={savedRegions} />.
							</>
						)}
					</>
				),
			});
			setSaveErrors(sectionErrors);
			return sectionErrors;
		}
		let deployedRegions = storesRun
			? currentSources(regions).flatMap((source) => source.regions)
			: sent.flatMap((d) => d.regions);
		let stoppedRegions: string[] = [];
		if (runs && volume.moveTo !== undefined && attaches) {
			stoppedRegions = deployedRegions.filter((region) => region !== volume.moveTo);
			deployedRegions = [volume.moveTo];
		}
		const { rolling, stopping } =
			targets !== undefined && runs && !attaches
				? regionChanges(draft, base)
				: { rolling: deployedRegions, stopping: stoppedRegions };
		const message =
			rolling.length + stopping.length === 0 ? (
				NO_REDEPLOY
			) : (
				<>
					{rolling.length > 0 && (
						<>
							Rolling out in <InlineCodeList names={rolling} />.
						</>
					)}
					{rolling.length > 0 && stopping.length > 0 && " "}
					{stopping.length > 0 && (
						<>
							Stopping in <InlineCodeList names={stopping} />.
						</>
					)}
				</>
			);
		await onDone(next, { tone: "info", title: withCode`Saved ${renamed ? name : resource.name}`, message });
		return {};
	};

	// Saving lasts until the page has reloaded what runs, so the next edit starts from it.
	const save = async (request: SaveRequest) => {
		setSaveErrors({});
		volumeSave.reset();
		setSaving(true);
		try {
			return await saveAll(request);
		} finally {
			setSaving(false);
		}
	};

	return {
		save,
		saving,
		saveErrors,
		refusedFolder: volumeSave.refusedFolder,
		leftover: volumeSave.leftover,
		clearSaveErrors: () => {
			setSaveErrors({});
		},
	};
}
