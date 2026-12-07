import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { GitHubUnavailableSchema, StartInstallationResponseSchema } from "@gen/loco/github/v1/github_pb";
import { expect, test } from "bun:test";

import { EXPIRED, failureOf, pendingFrom, setupFailure, setupStep, startedElsewhere } from "./github-install";

const params = (query: string) => new URLSearchParams(query);

test("the host's first redirect asks for authorization", () => {
	expect(setupStep(params("installation_id=42&setup_action=install&state=s1"))).toEqual({
		kind: "authorize",
		installationId: "42",
		state: "s1",
	});
});

test("the second redirect carries the code to finish with", () => {
	expect(setupStep(params("code=c1&state=s1"))).toEqual({
		kind: "complete",
		installationId: null,
		state: "s1",
		code: "c1",
	});
	expect(setupStep(params("installation_id=42&code=c1&state=s1"))).toEqual({
		kind: "complete",
		installationId: "42",
		state: "s1",
		code: "c1",
	});
});

test("a request awaiting approval or a link without its parts cannot continue", () => {
	expect(setupStep(params("setup_action=request&state=s1"))).toEqual({ kind: "requested" });
	expect(setupStep(params(""))).toEqual({ kind: "invalid" });
	expect(setupStep(params("installation_id=42"))).toEqual({ kind: "invalid" });
	expect(setupStep(params("state=s1"))).toEqual({ kind: "invalid" });
});

test("the pending connection keeps the state from the authorize page", () => {
	const started = create(StartInstallationResponseSchema, {
		installUrl: "https://github.example/apps/loco/installations/new?state=s1",
		authorizeUrl: "https://github.example/login/oauth/authorize?client_id=abc&state=s1",
	});
	expect(pendingFrom(started, "org-1", "/org/org-1/settings")).toEqual({
		state: "s1",
		authorizeUrl: started.authorizeUrl,
		orgId: "org-1",
		returnTo: "/org/org-1/settings",
	});
	expect(pendingFrom(started, "org-1", "/back", "42").installationId).toBe("42");
});

test("each failure of a connection is explained and says whether starting over helps", () => {
	expect(setupFailure(new ConnectError("x", Code.AlreadyExists))).toEqual({
		message: "This GitHub account is already connected to another Loco organization.",
		retry: false,
	});
	expect(setupFailure(new ConnectError("x", Code.PermissionDenied)).retry).toBe(true);
	expect(setupFailure(new ConnectError("x", Code.PermissionDenied)).message).toContain("owner or admin");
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

const link = (query: string) => setupStep(new URLSearchParams(query));
const stored = { state: "s1", authorizeUrl: "https://host.example/authorize?state=s1", orgId: "o1", returnTo: "/back" };

test("a returning link can continue when this tab started its connection", () => {
	expect(failureOf(link("code=c&state=s1"), { ...stored, installationId: "42" }, null)).toBeNull();
	expect(failureOf(link("code=c&state=s1&installation_id=42"), stored, null)).toBeNull();
	expect(failureOf(link("installation_id=42&state=s1"), stored, null)).toBeNull();
});

test("a link that this tab did not start or that lacks its installation is expired", () => {
	expect(failureOf(link("code=c&state=other"), { ...stored, installationId: "42" }, null)).toBe(EXPIRED);
	expect(failureOf(link("code=c&state=s1"), stored, null)).toBe(EXPIRED);
	expect(failureOf(link("code=c&state=s1&installation_id=42"), null, null)).toBe(EXPIRED);
});

test("a request awaiting approval, a link without its parts and an earlier rejection stop the page", () => {
	expect(failureOf(link("setup_action=request"), null, null)?.retry).toBe(false);
	expect(failureOf(link(""), null, null)?.message).toContain("missing what it needs");
	const rejected = { message: "no", retry: false };
	expect(failureOf(link("code=c&state=s1"), { ...stored, installationId: "42" }, rejected)).toBe(rejected);
});

test("an authorize link from another tab is told apart from one this tab started", () => {
	expect(startedElsewhere(link("installation_id=42&state=cli"), stored)).toBe(true);
	expect(startedElsewhere(link("installation_id=42&state=cli"), null)).toBe(true);
	expect(startedElsewhere(link("installation_id=42&state=s1"), stored)).toBe(false);
	expect(startedElsewhere(link("code=c&state=cli"), stored)).toBe(false);
});
