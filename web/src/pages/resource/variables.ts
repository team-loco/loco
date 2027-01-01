import { createConnectQueryKey } from "@connectrpc/connect-query";
import type { QueryClient } from "@tanstack/react-query";
import { getResourceEnv } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { ResourceOutput, ResourceOutputs } from "@gen/loco/resource/v1/resource_pb";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";

import { getServiceSpec } from "@/lib/deployment-utils";

import { isDeployed, type RegionView } from "./model";

function variablesKey(deployment: Deployment): string {
	const env = Object.entries(getServiceSpec(deployment)?.env ?? {}).toSorted(([a], [b]) => a.localeCompare(b));
	return JSON.stringify(env);
}

/** The deployed regions when their deployments run different variables, else none. */
export function regionsWithDifferentVariables(regions: RegionView[]): string[] {
	const deployed = regions
		.filter(isDeployed)
		.flatMap((r) => (r.current === undefined ? [] : [{ name: r.name, key: variablesKey(r.current) }]));
	return new Set(deployed.map((r) => r.key)).size > 1 ? deployed.map((r) => r.name).toSorted() : [];
}

/** Refetches the variables of one resource in one environment. */
export async function refreshVariables(client: QueryClient, resourceId: string, environmentId: string): Promise<void> {
	await client.invalidateQueries({
		queryKey: createConnectQueryKey({
			schema: getResourceEnv,
			input: { resourceId, environmentId },
			cardinality: "finite",
		}),
	});
}

const REF_RE = /\$\{\{\s*([a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}/g;
const SECRETS = "secrets";
export const HIDDEN = "••••";

/** The navigation state that opens a resource's settings with a variable staged. */
export interface AddVariableState {
	addVariable: { key: string; value: string };
}

/** The variable a navigation asks to stage, when its state holds one. */
export function stagedVariable(state: unknown): AddVariableState["addVariable"] | undefined {
	const staged = isRecord(state) ? state["addVariable"] : undefined;
	if (!isRecord(staged)) return undefined;
	const { key, value } = staged;
	return typeof key === "string" && typeof value === "string" ? { key, value } : undefined;
}

function isRecord(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null;
}

/** Why the browser does not know what a reference resolves against. */
export type Unknown = "loading" | "failed" | "unreadable";

/** What the references in a value resolve against: the environment's secrets and each resource's outputs. */
export interface ReferenceContext {
	environment: string;
	/** The slug of the resource being edited, when outputs hold its variables as written in the form. */
	self: string | undefined;
	secrets: ReadonlySet<string> | Unknown;
	outputs: ReadonlyMap<string, ReadonlyMap<string, string>> | Unknown;
}

export interface Resolution {
	tone: "ok" | "secret" | "unknown" | "bad";
	text: string;
}

/** The reference a variable uses to read key of source. */
export function referenceOf(source: string, key: string): string {
	return `\${{ ${source}.${key} }}`;
}

/** Whether other resources are offered the output: Loco's own, and the variables that connect to their resource. */
function isOffered(output: ResourceOutput): boolean {
	return output.builtIn || output.connection;
}

/** The outputs other resources are offered, connection variables first. */
export function offeredOutputs(outputs: readonly ResourceOutput[]): ResourceOutput[] {
	return outputs.filter(isOffered).toSorted((a, b) => Number(b.connection) - Number(a.connection));
}

/** An output's value as shown, with what its references stand for hidden. */
export function shownOutput(value: string): string {
	return value.replaceAll(REF_RE, HIDDEN);
}

/** The secrets and resource outputs available to the reference picker. */
export function referenceGroups(
	environment: string,
	secretNames: string[],
	resources: ResourceOutputs[],
	excludeResourceId?: string,
) {
	return [
		{
			title: `Secrets in ${environment}`,
			items: secretNames.map((name) => ({ name, value: "secret", key: name, ref: referenceOf("secrets", name) })),
		},
		...resources
			.filter((resource) => resource.resourceId !== excludeResourceId)
			.map((resource) => ({
				title: resource.resourceSlug,
				items: offeredOutputs(resource.outputs).map((output) => ({
					name: `${resource.resourceSlug}.${output.key}`,
					value: shownOutput(output.value),
					key: referenceKey(resource.resourceSlug, output.key),
					ref: referenceOf(resource.resourceSlug, output.key),
				})),
			})),
	].filter((group) => group.items.length > 0);
}

function unknownResolution(why: Unknown, what: string): Resolution {
	if (why === "loading") return { tone: "unknown", text: `Loading ${what}…` };
	const reason = why === "failed" ? `couldn’t load ${what}` : "needs read access to this workspace";
	return { tone: "unknown", text: `Preview unavailable: ${reason}` };
}

/** How a value with references resolves, or null when it has none. */
export function resolveReferences(value: string, ctx: ReferenceContext): Resolution | null {
	const refs = [...value.matchAll(REF_RE)];
	if (refs.length === 0) return null;
	const shown: string[] = [];
	let direct = false;
	for (const [, source = "", key = ""] of refs) {
		if (source === SECRETS) {
			if (typeof ctx.secrets === "string") return unknownResolution(ctx.secrets, "secrets");
			if (!ctx.secrets.has(key)) return { tone: "bad", text: `No secret named ${key} in ${ctx.environment}` };
			shown.push(HIDDEN);
			direct = true;
			continue;
		}
		if (typeof ctx.outputs === "string") return unknownResolution(ctx.outputs, "resources");
		const output = ctx.outputs.get(source);
		if (output === undefined) return { tone: "bad", text: `No resource named ${source}` };
		const resolved = output.get(key);
		const own = source === ctx.self;
		if (resolved === undefined) {
			// The API leaves out another resource's variables that do not resolve, so a missing key has two possible reasons.
			const unresolved = own ? "" : ", or its value doesn’t resolve";
			return { tone: "bad", text: `${source} doesn’t provide ${key}${unresolved}` };
		}
		shown.push(own ? resolved : resolved.replaceAll(REF_RE, HIDDEN));
	}
	if (refs.length === 1 && refs[0]?.[0] === value.trim()) {
		if (direct) return { tone: "secret", text: `secret in ${ctx.environment}, value hidden` };
		return { tone: "ok", text: `→ ${shown[0] ?? ""}` };
	}
	let index = 0;
	return { tone: "ok", text: `→ ${value.replaceAll(REF_RE, () => shown[index++] ?? "")}` };
}

/** The variable name a picked reference gets: a secret keeps its name, an output is prefixed with its resource. */
export function referenceKey(source: string, key: string): string {
	if (source === SECRETS) return key;
	return `${source.toUpperCase().replaceAll("-", "_")}_${key === "PRIVATE_URL" ? "URL" : key}`;
}
