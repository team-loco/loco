import { Code, ConnectError } from "@connectrpc/connect";
import { InstalledAccountStatus, type InstalledAccount } from "@gen/loco/github/v1/github_pb";

import { getErrorMessage } from "@/lib/error-handler";
import { isGitHubUnavailable, UNAVAILABLE_TEXT } from "@/lib/github-source";
import { removeStorage, writeStorage } from "@/lib/storage";

const STORAGE_KEY = "loco:github-install";

/** A connection the user confirmed in this tab, kept while they are on the host's pages. */
export interface PendingInstall {
	state: string;
	authorizeUrl: string;
	orgId: string;
	/** The dashboard address the user started from. */
	returnTo: string;
	/** The installation the host returned with after the user installed the app. */
	installationId?: string;
	/** The user has been sent to the install page. */
	installOpened?: boolean;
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

/** The connection an authorize page starts, once the user confirmed its organization. */
export function pendingFrom(
	authorizeUrl: string,
	orgId: string,
	returnTo: string,
	extra: Pick<PendingInstall, "installationId" | "installOpened"> = {},
): PendingInstall {
	const state = new URL(authorizeUrl).searchParams.get("state") ?? "";
	return { state, authorizeUrl, orgId, returnTo, ...extra };
}

export type SetupStep =
	| { kind: "authorized"; state: string; code: string }
	| { kind: "installed"; state: string; installationId: string }
	| { kind: "refused"; state: string; cancelled: boolean }
	| { kind: "requested" }
	| { kind: "invalid" };

/** What the host's redirect to the setup page means, from its query string. */
export function setupStep(search: URLSearchParams): SetupStep {
	const state = search.get("state") ?? "";
	const code = search.get("code") ?? "";
	const installationId = search.get("installation_id") ?? "";
	const error = search.get("error") ?? "";
	if (error !== "") return { kind: "refused", state, cancelled: error === "access_denied" };
	if (search.get("setup_action") === "request") return { kind: "requested" };
	if (state !== "" && code !== "") return { kind: "authorized", state, code };
	if (/^[1-9]\d*$/.test(installationId)) return { kind: "installed", state, installationId };
	return { kind: "invalid" };
}

/** The tab's connection when the link belongs to it; null for one that began elsewhere, such as the CLI's. */
export function ownPending(step: SetupStep, pending: PendingInstall | null): PendingInstall | null {
	if ("state" in step && step.state !== pending?.state) return null;
	return pending;
}

export type AfterAuthorize = { kind: "connect"; installationId: string } | { kind: "install" } | { kind: "choose" };

/**
 * What follows the list of accounts. A connection from elsewhere always asks, since the user has not
 * confirmed its organization. One from this tab connects the account the user installed the app on, and
 * opens the install page once when there is nothing to choose or explain.
 */
export function afterAuthorize(accounts: readonly InstalledAccount[], own: PendingInstall | null): AfterAuthorize {
	if (own === null) return { kind: "choose" };
	const { installationId } = own;
	if (installationId !== undefined) {
		const installed = accounts.find((account) => account.installationId.toString() === installationId);
		return installed?.status === InstalledAccountStatus.AVAILABLE
			? { kind: "connect", installationId }
			: { kind: "choose" };
	}
	const nothingToShow = accounts.every((account) => account.status === InstalledAccountStatus.CONNECTED);
	return nothingToShow && own.installOpened !== true ? { kind: "install" } : { kind: "choose" };
}

export interface SetupFailure {
	message: string;
	/** Whether starting over can help; false when the account belongs to another organization. */
	retry: boolean;
}

export const EXPIRED: SetupFailure = {
	message: "This connection link expired or was already used.",
	retry: true,
};

const INCOMPLETE: SetupFailure = {
	message: "This page is the end of a GitHub connection, and the link is missing what it needs.",
	retry: true,
};
const REQUESTED: SetupFailure = {
	message:
		"An owner of the GitHub account has to approve the install first. Once they have, an owner can connect the account to Loco.",
	retry: false,
};

const CANCELLED: SetupFailure = {
	message: "You cancelled on GitHub, so no account was connected.",
	retry: true,
};
const REFUSED: SetupFailure = {
	message: "GitHub didn't let Loco check your accounts.",
	retry: true,
};

/** Added to a failure of a connection this tab did not start, whose organization the page does not know. */
export const START_AGAIN_ELSEWHERE =
	"If you started from the loco command, run it again. Otherwise connect from the organization settings.";

/** Why a link cannot continue, or null when it can. */
export function linkFailure(step: SetupStep): SetupFailure | null {
	switch (step.kind) {
		case "requested":
			return REQUESTED;
		case "invalid":
			return INCOMPLETE;
		case "refused":
			return step.cancelled ? CANCELLED : REFUSED;
		case "authorized":
		case "installed":
			return null;
	}
}

/** A failed call in plain words. */
export function setupFailure(error: unknown): SetupFailure {
	if (isGitHubUnavailable(error)) return { message: UNAVAILABLE_TEXT, retry: false };
	if (error instanceof ConnectError) {
		if (error.code === Code.AlreadyExists) {
			return { message: "This GitHub account is already connected to another Loco organization.", retry: false };
		}
		if (error.code === Code.PermissionDenied) {
			return {
				message:
					"You can't connect this GitHub account. You need to be an owner of the account on GitHub and an admin of the Loco organization.",
				retry: true,
			};
		}
		if (error.code === Code.FailedPrecondition) return EXPIRED;
	}
	return { message: getErrorMessage(error, "Couldn't connect the GitHub account"), retry: true };
}
