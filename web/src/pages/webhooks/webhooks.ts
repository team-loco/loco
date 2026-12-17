import { Code, ConnectError } from "@connectrpc/connect";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import { listWebhookDeliveries } from "@gen/loco/webhook/v1/webhook-WebhookService_connectquery";
import { WebhookFormat, type WebhookDelivery } from "@gen/loco/webhook/v1/webhook_pb";
import type { QueryClient } from "@tanstack/react-query";

import { pluralize } from "@/lib/format";
import { formatDuration, formatRelative, maybeTsMs, tsMs } from "@/lib/time";

import { INSTALLATION_WEBHOOK_EVENT_TYPES, WEBHOOK_EVENT_TYPES } from "../settings/audit-events";

export const DELIVERY_TICKS = 24;

/** What a webhook's deliveries look like, as the API picks it from the URL. */
export const FORMAT_LABEL: Record<WebhookFormat, string> = {
	[WebhookFormat.UNSPECIFIED]: "Signed JSON",
	[WebhookFormat.GENERIC]: "Signed JSON",
	[WebhookFormat.SLACK]: "Slack message",
	[WebhookFormat.DISCORD]: "Discord message",
};

const SLACK_HOSTS: ReadonlySet<string> = new Set(["hooks.slack.com", "hooks.slack-gov.com"]);
const DISCORD_HOSTS: ReadonlySet<string> = new Set([
	"discord.com",
	"discordapp.com",
	"ptb.discord.com",
	"canary.discord.com",
]);
const DISCORD_WEBHOOK_PATH = /^\/api(?:\/v\d+)?\/webhooks\/\d+\/[^/]+(\/slack)?\/?$/;

// Reads the URL the way Go's url.Parse does.
const URL_PARTS = /^[a-z][a-z0-9+.-]*:\/\/(?:[^/?#@]*@)?([a-z0-9.-]+)(?::\d*)?(\/[^?#]*)?(?:[?#].*)?$/i;
const BAD_ESCAPE = /%(?![0-9a-f]{2})/i;

function hasControlChar(value: string): boolean {
	for (let i = 0; i < value.length; i++) {
		const code = value.charCodeAt(i);
		if (code < 0x20 || code === 0x7f) return true;
	}
	return false;
}

/** The format the API picks for a webhook URL; mirrors `FormatFor` in api/webhooks/format.go. */
export function formatFor(rawUrl: string): "generic" | "slack" | "discord" {
	const parts = hasControlChar(rawUrl) ? null : URL_PARTS.exec(rawUrl);
	if (parts === null) return "generic";
	const host = (parts[1] ?? "").toLowerCase();
	const encodedPath = parts[2] ?? "";
	if (BAD_ESCAPE.test(encodedPath)) return "generic";
	const path = encodedPath.replace(/%([0-9a-f]{2})/gi, (_, hex: string) => String.fromCharCode(parseInt(hex, 16)));
	if (SLACK_HOSTS.has(host) && path.startsWith("/services/")) return "slack";
	if (!DISCORD_HOSTS.has(host)) return "generic";
	const match = DISCORD_WEBHOOK_PATH.exec(path);
	if (match === null) return "generic";
	return match[1] === undefined ? "discord" : "slack";
}

/** The line under the URL field when the URL is a Slack or Discord webhook. */
export const CHAT_FORMAT_HINT = "Loco will auto-format each event for Discord and Slack webhooks.";

export const STATUS_SUCCEEDED = "succeeded";
export const STATUS_FAILED = "failed";
export const STATUS_PENDING = "pending";

export type Tick = "ok" | "warn" | "err" | "off";

export function deliveryTick(d: WebhookDelivery): Tick {
	if (d.status === STATUS_SUCCEEDED) return "ok";
	if (d.status === STATUS_FAILED) return "err";
	return d.lastError === "" ? "off" : "warn";
}

export function deliveryLabel(d: WebhookDelivery): string {
	if (d.status === STATUS_SUCCEEDED) return "Delivered";
	if (d.status === STATUS_FAILED) return "Failed";
	if (d.status === STATUS_PENDING) return d.lastError === "" ? "Pending" : "Retrying";
	return d.status;
}

/** Every cached delivery list, in the table's rows and in the drawer. */
export async function refreshDeliveries(client: QueryClient): Promise<void> {
	await client.invalidateQueries({
		queryKey: createConnectQueryKey({
			schema: listWebhookDeliveries,
			cardinality: undefined,
		}),
	});
}

/** A pending delivery is still waiting for its first attempt or a retry, so its list changes without a user action. */
export function hasPending(deliveries: readonly WebhookDelivery[] | undefined): boolean {
	return deliveries?.some((d) => d.status === STATUS_PENDING) ?? false;
}

export interface TickMark {
	id: string;
	tick: Tick;
	tip: string;
}

export function tickStrip(newestFirst: readonly WebhookDelivery[]): TickMark[] {
	return newestFirst
		.slice(0, DELIVERY_TICKS)
		.toReversed()
		.map((d) => ({
			id: d.id,
			tick: deliveryTick(d),
			tip: `${d.eventType}, ${deliveryLabel(d)}`,
		}));
}

export function deliveryWhen(d: WebhookDelivery, nowMs: number): string {
	const nextMs = maybeTsMs(d.nextAttemptAt);
	if (d.status === STATUS_PENDING && nextMs !== undefined && nextMs > nowMs) {
		return `retry in ${formatDuration(nextMs - nowMs)}`;
	}
	return formatRelative(maybeTsMs(d.deliveredAt) ?? tsMs(d.createdAt), nowMs, { past: true });
}

export function isPrivateAddress(value: string): boolean {
	if (!URL.canParse(value)) return false;
	const host = new URL(value).hostname.toLowerCase();
	if (host === "localhost" || host.endsWith(".localhost")) return true;
	const octets = host.split(".").map(Number);
	return (
		octets.length === 4 &&
		(octets[0] === 127 ||
			octets[0] === 10 ||
			(octets[0] === 192 && octets[1] === 168) ||
			(octets[0] === 169 && octets[1] === 254) ||
			(octets[0] === 172 && octets[1] !== undefined && octets[1] >= 16 && octets[1] <= 31))
	);
}

export function deliveryDetail(d: WebhookDelivery): string | null {
	if (d.lastError === "" || d.status === STATUS_SUCCEEDED) return null;
	return `${d.lastError}, ${pluralize(d.attempts, "attempt")}`;
}

export function isWebhookUrl(value: string, installation = false): boolean {
	if (!URL.canParse(value)) return false;
	const url = new URL(value);
	if (url.username !== "" || url.password !== "") return false;
	return url.protocol === "https:" || (installation && url.protocol === "http:");
}

export function isUrlRejection(error: unknown): boolean {
	return error instanceof ConnectError && error.code === Code.InvalidArgument;
}

export function eventsSummary(types: readonly string[]): string {
	return types.length === 0 ? "All events" : pluralize(types.length, "event");
}

const RUNTIME_ALERTS: ReadonlySet<string> = new Set(["resource.degraded", "resource.recovered"]);

const GROUPS: readonly { label: string; subjects: readonly string[] }[] = [
	{ label: "Runtime alerts", subjects: ["runtime"] },
	{ label: "Installation alerts", subjects: ["alert"] },
	{ label: "Clusters", subjects: ["cluster"] },
	{ label: "Organizations", subjects: ["org", "org_member", "invitation"] },
	{
		label: "Users and sessions",
		subjects: ["user", "session", "user_sessions", "cli_login"],
	},
	{ label: "System roles", subjects: ["system_role"] },
	{ label: "Deployments", subjects: ["deployment"] },
	{ label: "Builds", subjects: ["build"] },
	{ label: "Resources", subjects: ["resource"] },
	{ label: "Domains", subjects: ["domain"] },
	{ label: "Environments", subjects: ["environment"] },
	{ label: "Secrets", subjects: ["secret", "secret_key"] },
	{ label: "Members", subjects: ["member"] },
	{ label: "Tokens", subjects: ["token"] },
	{ label: "Workspace", subjects: ["workspace", "webhook"] },
];

const ORGANIZATION_SUBJECTS: ReadonlySet<string> = new Set(["org", "org_member", "invitation"]);

function subjectOf(type: string): string {
	return RUNTIME_ALERTS.has(type) ? "runtime" : type.slice(0, type.indexOf("."));
}

interface EventGroup {
	label: string;
	types: string[];
}

export function groupCountLabel(selected: number, total: number): string {
	return selected === 0 ? pluralize(total, "event") : `${selected.toString()} of ${total.toString()}`;
}

export function chosenLabel(selected: number, total: number): string {
	return selected === 0 ? "None chosen yet" : `${selected.toString()} of ${pluralize(total, "event")}`;
}

export function webhookEventGroups(types?: readonly string[], installation = false): EventGroup[] {
	const available = types ?? (installation ? INSTALLATION_WEBHOOK_EVENT_TYPES : WEBHOOK_EVENT_TYPES);
	return groupWebhookEvents(
		available.filter((t) => t !== "webhook.test" && (installation || !ORGANIZATION_SUBJECTS.has(subjectOf(t)))),
	);
}

export function groupWebhookEvents(types: readonly string[]): EventGroup[] {
	const known = new Set(GROUPS.flatMap((g) => g.subjects));
	const groups = [
		...GROUPS.map((g) => ({
			label: g.label,
			types: types.filter((t) => g.subjects.includes(subjectOf(t))),
		})),
		{ label: "Other", types: types.filter((t) => !known.has(subjectOf(t))) },
	];
	return groups.filter((g) => g.types.length > 0);
}
