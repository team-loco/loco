import { Code, ConnectError } from "@connectrpc/connect";
import { InlineCodeList, withCode } from "@/components/design/InlineCode";
import { callUnaryMethod, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { createResourceDomain, deleteResourceDomain } from "@gen/loco/domain/v1/domain-DomainService_connectquery";
import { DomainType } from "@gen/loco/domain/v1/domain_pb";
import {
	getResource,
	getResourceEnv,
	updateResource,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { GetResourceEnvResponse, Resource } from "@gen/loco/resource/v1/resource_pb";

import { resourceConfiguration } from "@/lib/resource-regions";
import { resolveDraftImage } from "@/hooks/useImageCheck";
import { getErrorMessage } from "@/lib/error-handler";

import { refreshVariables } from "./variables";

import type { Notice, RegionView } from "./model";
import {
	FAILURE_POLICY_KEYS,
	REGION_MAP_KEYS,
	domainsChange,
	effectiveDraft,
	failurePolicyChanged,
	failurePolicyFrom,
	plainEnv,
	planSave,
	regionChanges,
	regionTargets,
	resolved,
	type Baseline,
	type DraftErrors,
	type SettingsDraft,
	variablesChanged,
} from "./settings-draft";

const SECTION_IDS: Partial<Record<keyof SettingsDraft, string>> = {
	name: "set-general",
	description: "set-general",
	image: "set-image",
	command: "set-command",
	args: "set-command",
	scaling: "set-scaling",
	cpu: "set-size",
	memory: "set-size",
	regions: "set-regions",
	restartPolicy: "set-deployment",
	maxRestarts: "set-deployment",
	deployTimeout: "set-deployment",
	observability: "set-observability",
	port: "set-net",
	isPublic: "set-net",
	subdomain: "set-net",
	appDomain: "set-net",
	health: "set-health",
	added: "set-env",
	env: "set-env",
	removedEnv: "set-env",
};

const SPEC_KEYS = ["image", "port", "health", "observability", "command", "args"] as const;

const DOMAIN_KEYS = ["isPublic", "subdomain", "appDomain"] as const;

const VARIABLE_KEYS = ["added", "env", "removedEnv"] as const;

function omit(draft: SettingsDraft, keys: readonly (keyof SettingsDraft)[]): SettingsDraft {
	return Object.fromEntries(Object.entries(draft).filter(([k]) => !keys.some((key) => key === k)));
}

/** What a save works from, read when it starts. */
export interface SaveRequest {
	resource: Resource;
	environmentId: string;
	regions: RegionView[];
	/** What runs now; the resource updates and domains run only where it differs from the draft. */
	base: Baseline;
	draft: SettingsDraft;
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
	const update = useMutation(updateResource);
	const addDomain = useMutation(createResourceDomain);
	const removeDomain = useMutation(deleteResourceDomain);
	const deploy = useMutation(createDeployment);
	const transport = useTransport();
	const queryClient = useQueryClient();

	// The API refuses a stale region map with FAILED_PRECONDITION; only a moved revision means someone else saved first.
	const revisionMoved = async (err: unknown, resource: Resource, environmentId: string) => {
		if (!(err instanceof ConnectError) || err.code !== Code.FailedPrecondition) return false;
		try {
			const latest = await callUnaryMethod(transport, getResource, {
				key: { case: "resourceId", value: resource.id },
			});
			const latestConfiguration =
				latest.resource === undefined ? undefined : resourceConfiguration(latest.resource, environmentId);
			return latestConfiguration?.revision !== resourceConfiguration(resource, environmentId)?.revision;
		} catch {
			return false;
		}
	};

	const saveAll = async ({ resource, environmentId, regions, base, draft: raw, validate }: SaveRequest) => {
		const resourceId = resource.id;
		const configuration = resourceConfiguration(resource, environmentId);
		const domains = resource.domains.filter((domain) => domain.environmentId === environmentId);
		let draft = effectiveDraft(raw, base);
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

		let current: GetResourceEnvResponse | undefined;
		if (variablesChanged(draft)) {
			try {
				current = await callUnaryMethod(transport, getResourceEnv, { resourceId, environmentId });
			} catch (err) {
				await onDone(raw, {
					tone: "bad",
					title: withCode`Couldn't save ${resource.name}`,
					message: getErrorMessage(err, "Failed to load its variables"),
				});
				return;
			}
		}
		if (draft.image !== undefined) {
			try {
				const image = await resolveDraftImage(queryClient, transport, resource.workspaceId, draft.image);
				draft = { ...draft, image: image.image };
			} catch (err) {
				await onDone(raw, {
					tone: "bad",
					title: withCode`Couldn't save ${resource.name}`,
					message: getErrorMessage(err, "Failed to resolve its image"),
				});
				return;
			}
		}
		// The plan this save sends is the one validated here, before anything changes.
		const deploys = planSave(regions, draft, base, plainEnv(current?.env ?? {}, draft));
		const [problem] = Object.values(validate(current?.env ?? {}, deploys.length > 0));
		if (problem !== undefined) {
			await onDone(raw, { tone: "bad", title: withCode`Couldn't save ${resource.name}`, message: problem });
			return;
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
							domainSource: DomainType.APP,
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

		const spec = configuration?.spec?.spec;
		const targets = regionTargets(spec?.case === "service" ? spec.value.regions : {}, draft, base);
		if (targets !== undefined) {
			try {
				await update.mutateAsync({
					resourceId,
					environmentId,
					regions: { targets },
					revision: configuration?.revision ?? 0n,
				});
				next = omit(next, REGION_MAP_KEYS);
			} catch (err) {
				if (await revisionMoved(err, resource, environmentId)) {
					await onDone(omit(next, REGION_MAP_KEYS), {
						tone: "warn",
						title: withCode`${resource.name} changed since you opened it`,
						message: "Showing its current regions and scaling. Make your region changes again.",
					});
					return;
				}
				failed("Regions", REGION_MAP_KEYS, err);
			}
		}
		if (failurePolicyChanged(draft, base)) {
			await attempt(
				"Deployment behavior",
				FAILURE_POLICY_KEYS,
				async () =>
					await update.mutateAsync({
						resourceId,
						environmentId,
						failurePolicy: failurePolicyFrom(resolved(draft, base)),
					}),
			);
		}

		// Without the domain change, only the deployments the other settings change are sent.
		const sent = domainsSaved
			? deploys
			: planSave(regions, omit(draft, DOMAIN_KEYS), base, plainEnv(current?.env ?? {}, draft));
		const savedRegions: string[] = [];
		for (const planned of sent) {
			try {
				await deploy.mutateAsync({
					resourceId,
					regions: planned.regions,
					spec: planned.spec,
					environmentId,
					commit: planned.commit,
					removeHealthCheck: draft.health?.form.enabled === false,
				});
				savedRegions.push(...planned.regions);
			} catch (err) {
				failed(planned.regions.join(", "), [...SPEC_KEYS, ...DOMAIN_KEYS, ...VARIABLE_KEYS], err);
			}
		}
		// Once any deployment saved, the deployment settings clear: the reload shows what each region runs.
		if (sent.length === 0 || savedRegions.length > 0) next = omit(next, [...SPEC_KEYS, ...VARIABLE_KEYS]);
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
			return;
		}
		const { rolling, stopping } =
			targets === undefined ? { rolling: sent.flatMap((d) => d.regions), stopping: [] } : regionChanges(draft, base);
		const message =
			rolling.length + stopping.length === 0 ? (
				"No redeploy needed."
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
	};

	// Saving lasts until the page has reloaded what runs, so the next edit starts from it.
	const save = async (request: SaveRequest) => {
		setSaveErrors({});
		setSaving(true);
		try {
			await saveAll(request);
		} finally {
			setSaving(false);
		}
	};

	return {
		save,
		saving,
		saveErrors,
		clearSaveErrors: () => {
			setSaveErrors({});
		},
	};
}
