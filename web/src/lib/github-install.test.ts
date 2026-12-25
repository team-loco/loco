import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { GitHubUnavailableSchema, InstalledAccountSchema, InstalledAccountStatus } from "@gen/loco/github/v1/github_pb";
import { expect, test } from "bun:test";

import { afterAuthorize, linkFailure, ownPending, pendingFrom, setupFailure, setupStep } from "./github-install";

const link = (query: string) => setupStep(new URLSearchParams(query));

test("the host's redirects say whether the user authorized, installed, cancelled or asked for approval", () => {
	expect(link("code=c1&state=s1")).toEqual({ kind: "authorized", state: "s1", code: "c1" });
	expect(link("installation_id=42&setup_action=install&state=s1")).toEqual({
		kind: "installed",
		installationId: "42",
		state: "s1",
	});
	expect(link("installation_id=42&setup_action=install")).toEqual({
		kind: "installed",
		installationId: "42",
		state: "",
	});
	expect(link("error=access_denied&error_description=x&state=s1")).toEqual({
		kind: "refused",
		state: "s1",
		cancelled: true,
	});
	expect(link("setup_action=request&state=s1")).toEqual({ kind: "requested" });
});

test("a link without its parts cannot continue", () => {
	for (const query of ["", "state=s1", "code=c1", "installation_id=x&state=s1"]) {
		expect(link(query)).toEqual({ kind: "invalid" });
	}
});

test("only a cancelled, refused, unapproved or incomplete link stops the page", () => {
	expect(linkFailure(link("code=c&state=s1"))).toBeNull();
	expect(linkFailure(link("installation_id=42"))).toBeNull();
	expect(linkFailure(link("error=access_denied&state=s1"))?.message).toContain("You cancelled");
	expect(linkFailure(link("error=application_suspended&state=s1"))?.message).not.toContain("You cancelled");
	expect(linkFailure(link("setup_action=request"))?.retry).toBe(false);
	expect(linkFailure(link(""))?.message).toContain("missing what it needs");
});

const pending = pendingFrom("https://host.example/authorize?client_id=abc&state=s1", "org-1", "/back");

test("a link belongs to the tab only when it carries the state the tab started with", () => {
	expect(pending.state).toBe("s1");
	expect(ownPending(link("code=c&state=s1"), pending)).toBe(pending);
	expect(ownPending(link("code=c&state=cli"), pending)).toBeNull();
	expect(ownPending(link("installation_id=42"), pending)).toBeNull();
	expect(ownPending(link("code=c&state=s1"), null)).toBeNull();
});

const account = (installationId: bigint, status: InstalledAccountStatus) =>
	create(InstalledAccountSchema, { installationId, login: `account-${installationId}`, status });
const { AVAILABLE, CONNECTED, NOT_ADMIN } = InstalledAccountStatus;

test("the install page opens once when there is no account to choose or explain", () => {
	expect(afterAuthorize([], pending)).toEqual({ kind: "install" });
	expect(afterAuthorize([account(1n, CONNECTED)], pending)).toEqual({ kind: "install" });
	expect(afterAuthorize([], { ...pending, installOpened: true })).toEqual({ kind: "choose" });
	expect(afterAuthorize([account(1n, NOT_ADMIN)], pending)).toEqual({ kind: "choose" });
	expect(afterAuthorize([account(1n, AVAILABLE)], pending)).toEqual({ kind: "choose" });
});

test("an account the user installed the app on connects without asking only when it is available", () => {
	const installed = { ...pending, installOpened: true, installationId: "2" };
	const other = account(1n, AVAILABLE);
	expect(afterAuthorize([other, account(2n, AVAILABLE)], installed)).toEqual({ kind: "connect", installationId: "2" });
	expect(afterAuthorize([other, account(2n, NOT_ADMIN)], installed)).toEqual({ kind: "choose" });
	expect(afterAuthorize([other], installed)).toEqual({ kind: "choose" });
	expect(afterAuthorize([], { ...pending, installationId: "2" })).toEqual({ kind: "choose" });
});

test("a connection that began elsewhere always asks", () => {
	expect(afterAuthorize([], null)).toEqual({ kind: "choose" });
	expect(afterAuthorize([account(1n, AVAILABLE)], null)).toEqual({ kind: "choose" });
});

test("each failure of a connection is explained and says whether starting over helps", () => {
	expect(setupFailure(new ConnectError("x", Code.AlreadyExists))).toEqual({
		message: "This GitHub account is already connected to another Loco organization.",
		retry: false,
	});
	expect(setupFailure(new ConnectError("x", Code.PermissionDenied)).retry).toBe(true);
	expect(setupFailure(new ConnectError("x", Code.PermissionDenied)).message).toContain("an owner of the account");
	expect(setupFailure(new ConnectError("x", Code.FailedPrecondition)).message).toContain("expired or was already used");
	const unavailable = new ConnectError("x", Code.FailedPrecondition, undefined, [
		{ desc: GitHubUnavailableSchema, value: create(GitHubUnavailableSchema) },
	]);
	expect(setupFailure(unavailable)).toEqual({
		message: "Deploying from a repository isn't set up on this Loco server.",
		retry: false,
	});
	expect(setupFailure(new ConnectError("GitHub is down", Code.Unavailable))).toEqual({
		message: "GitHub is down.",
		retry: true,
	});
});
