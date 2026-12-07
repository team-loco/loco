import { Code, ConnectError } from "@connectrpc/connect";
import type { StartInstallationResponse } from "@gen/loco/github/v1/github_pb";

import { getErrorMessage } from "@/lib/error-handler";
import { isGitHubUnavailable, UNAVAILABLE_TEXT } from "@/lib/github-source";
import { removeStorage, writeStorage } from "@/lib/storage";

const STORAGE_KEY = "loco:github-install";

/** A connection the user started in this tab, kept until the host sends them back with a code. */
export interface PendingInstall {
	state: string;
	authorizeUrl: string;
	orgId: string;
	/** The dashboard address the user started from. */
	returnTo: string;
	installationId?: string;
}

function isPending(value: unknown): value is PendingInstall {
	if (typeof value !== "object" || value === null) return false;
	const v = value as Record<string, unknown>;
	return (
		typeof v["state"] === "string" &&
		typeof v["authorizeUrl"] === "string" &&
		typeof v["orgId"] === "string" &&
		typeof v["returnTo"] === "string"
	);
}

// The connection spans page loads in one tab, so it lives in session storage.
export function readPending(): PendingInstall | null {
	try {
		const value: unknown = JSON.parse(window.sessionStorage.getItem(STORAGE_KEY) ?? "null");
		return isPending(value) ? value : null;
	} catch {
		return null;
	}
}

export function writePending(pending: PendingInstall): void {
	writeStorage(STORAGE_KEY, JSON.stringify(pending), "session");
}

export function clearPending(): void {
	removeStorage(STORAGE_KEY, "session");
}

/** The pending connection for a started installation; the install page comes first unless the app is already installed. */
export function pendingFrom(
	started: StartInstallationResponse,
	orgId: string,
	returnTo: string,
	installationId?: string,
): PendingInstall {
	const state = new URL(started.authorizeUrl).searchParams.get("state") ?? "";
	return {
		state,
		authorizeUrl: started.authorizeUrl,
		orgId,
		returnTo,
		...(installationId === undefined ? {} : { installationId }),
	};
}

export type SetupStep =
	| { kind: "authorize"; installationId: string; state: string }
	| { kind: "complete"; installationId: string | null; state: string; code: string }
	| { kind: "requested" }
	| { kind: "invalid" };

/** What the host's redirect to the setup page asks for, from its query string. */
export function setupStep(search: URLSearchParams): SetupStep {
	const state = search.get("state") ?? "";
	const code = search.get("code") ?? "";
	const installationId = search.get("installation_id") ?? "";
	if (search.get("setup_action") === "request") return { kind: "requested" };
	if (state !== "" && code !== "")
		return { kind: "complete", installationId: installationId === "" ? null : installationId, state, code };
	if (state !== "" && installationId !== "") return { kind: "authorize", installationId, state };
	return { kind: "invalid" };
}

export interface SetupFailure {
	message: string;
	/** Whether starting over can help; false when the account belongs to another organization. */
	retry: boolean;
}

export const EXPIRED: SetupFailure = {
	message: "This connection link expired or was already used. Start the connection again.",
	retry: true,
};

const INCOMPLETE: SetupFailure = {
	message:
		"This page is the end of a GitHub connection, and the link is missing what it needs. Start again from the organization settings.",
	retry: true,
};
const REQUESTED: SetupFailure = {
	message: "The GitHub account's owner has to approve the request first. Connect again once they have.",
	retry: false,
};

/** The installation a returning link completes: the one it names, else the one the tab stored. */
export function completingInstallation(step: SetupStep, pending: PendingInstall | null): string | undefined {
	return step.kind === "complete" ? (step.installationId ?? pending?.installationId) : undefined;
}

/** Whether the tab started the connection this link belongs to. */
function startedHere(step: SetupStep, pending: PendingInstall | null): boolean {
	return "state" in step && pending?.state === step.state;
}

/** A connection that began outside this tab, such as the CLI's, and returns to authorize. */
export function startedElsewhere(
	step: SetupStep,
	pending: PendingInstall | null,
): step is Extract<SetupStep, { kind: "authorize" }> {
	return step.kind === "authorize" && !startedHere(step, pending);
}

/** Why the page cannot continue with this link, or null when it can. */
export function failureOf(
	step: SetupStep,
	pending: PendingInstall | null,
	rejected: SetupFailure | null,
): SetupFailure | null {
	if (rejected !== null) return rejected;
	switch (step.kind) {
		case "requested":
			return REQUESTED;
		case "invalid":
			return INCOMPLETE;
		case "authorize":
			return null;
		case "complete": {
			const known = startedHere(step, pending) && completingInstallation(step, pending) !== undefined;
			return known ? null : EXPIRED;
		}
	}
}

/** A failed completion in plain words. */
export function setupFailure(error: unknown): SetupFailure {
	if (isGitHubUnavailable(error)) return { message: UNAVAILABLE_TEXT, retry: false };
	if (error instanceof ConnectError) {
		if (error.code === Code.AlreadyExists) {
			return { message: "This GitHub account is already connected to another Loco organization.", retry: false };
		}
		if (error.code === Code.PermissionDenied) {
			return {
				message:
					"You can't connect this GitHub account. Only an owner or admin of the account can, and it must be the same person who started the connection.",
				retry: true,
			};
		}
		if (error.code === Code.FailedPrecondition) return EXPIRED;
	}
	return { message: getErrorMessage(error, "Couldn't connect the GitHub account"), retry: true };
}
