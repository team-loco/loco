import { Code, ConnectError } from "@connectrpc/connect";
import type { StartInstallationResponse } from "@gen/loco/github/v1/github_pb";

import { getErrorMessage } from "@/lib/error-handler";
import { isGitHubUnavailable, UNAVAILABLE_TEXT } from "@/lib/github-source";

export const SETUP_PATH = "/github/setup";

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
		const raw = window.sessionStorage.getItem(STORAGE_KEY);
		const value: unknown = raw === null ? null : JSON.parse(raw);
		return isPending(value) ? value : null;
	} catch {
		return null;
	}
}

export function writePending(pending: PendingInstall): void {
	try {
		window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(pending));
	} catch {
		// Without storage the connection cannot finish; the setup page then asks to start again.
	}
}

export function clearPending(): void {
	try {
		window.sessionStorage.removeItem(STORAGE_KEY);
	} catch {
		// Nothing was stored.
	}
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
		if (error.code === Code.FailedPrecondition) {
			return { message: "This connection link expired or was already used. Start the connection again.", retry: true };
		}
	}
	return { message: getErrorMessage(error, "Couldn't connect the GitHub account"), retry: true };
}
