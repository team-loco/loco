import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	GitHubUnavailableSchema,
	InstallationRequiredSchema,
	InstallationSchema,
	SourceSchema,
} from "@gen/loco/github/v1/github_pb";
import { expect, test } from "bun:test";

import {
	EMPTY_SOURCE,
	builderLabel,
	dockerfileError,
	firstSourceError,
	folderError,
	isGitHubUnavailable,
	isRevisionConflict,
	sameSource,
	shortSha,
	sourceDockerfile,
	sourceErrors,
	sourceFolder,
	sourceToForm,
} from "./github-source";

const form = { ...EMPTY_SOURCE, installationId: "7", repository: "acme/web", branch: "main" };

test("a folder is the repository root or a relative directory", () => {
	for (const folder of ["", ".", "  ", "apps/web", "a/b/c"]) expect(folderError(folder)).toBeNull();
	for (const folder of ["/apps", "apps/", "../up", "a/../b", "a//b", "./a"]) expect(folderError(folder)).not.toBeNull();
});

test("a Dockerfile path is optional and relative", () => {
	for (const path of ["", "  ", "Dockerfile", "docker/prod.Dockerfile"]) expect(dockerfileError(path)).toBeNull();
	for (const path of ["/Dockerfile", "docker/", "../Dockerfile", "a/./b"]) expect(dockerfileError(path)).not.toBeNull();
});

test("a source needs a repository and a branch, and reports the first problem", () => {
	expect(firstSourceError(sourceErrors(form))).toBeNull();
	expect(sourceErrors({ ...form, repository: "" }).repository).toBe("Choose a repository");
	expect(sourceErrors({ ...form, branch: " " }).branch).toBe("Choose a branch");
	expect(firstSourceError(sourceErrors({ ...form, repository: "", folder: "/x" }))).toBe("Choose a repository");
	expect(firstSourceError(sourceErrors({ ...form, folder: "/x" }))).toContain("folder");
});

test("an empty folder saves as the root and an empty Dockerfile path as unset", () => {
	expect(sourceFolder({ folder: "  " })).toBe(".");
	expect(sourceFolder({ folder: " apps/web " })).toBe("apps/web");
	expect(sourceDockerfile({ dockerfilePath: "  " })).toBeUndefined();
	expect(sourceDockerfile({ dockerfilePath: " ci/Dockerfile " })).toBe("ci/Dockerfile");
});

test("a saved source selects the installation whose account owns the repository", () => {
	const installations = [
		create(InstallationSchema, { id: 1n, accountLogin: "other" }),
		create(InstallationSchema, { id: 7n, accountLogin: "Acme" }),
	];
	const source = create(SourceSchema, {
		repository: "acme/web",
		branch: "main",
		folder: "apps",
		dockerfilePath: "Dockerfile.prod",
	});
	expect(sourceToForm(source, installations)).toEqual({
		installationId: "7",
		repository: "acme/web",
		branch: "main",
		folder: "apps",
		dockerfilePath: "Dockerfile.prod",
	});
	expect(sourceToForm(source, []).installationId).toBe("");
});

test("two forms are the same source when their saved values match", () => {
	expect(sameSource(form, { ...form, folder: "." })).toBe(true);
	expect(sameSource(form, { ...form, folder: "" })).toBe(true);
	expect(sameSource(form, { ...form, branch: "dev" })).toBe(false);
	expect(sameSource(form, { ...form, dockerfilePath: "Dockerfile" })).toBe(false);
});

test("a commit shows its first seven characters", () => {
	expect(shortSha("0123456789abcdef0123456789abcdef01234567")).toBe("0123456");
	expect(shortSha("abc")).toBe("abc");
});

test("the builder says what builds the source", () => {
	expect(builderLabel(undefined)).toBe("Dockerfile in the folder, else Railpack");
	expect(builderLabel("ci/Dockerfile")).toBe("Dockerfile ci/Dockerfile");
});

test("errors tell an unconfigured server and a moved revision apart", () => {
	const unavailable = new ConnectError("not configured", Code.FailedPrecondition, undefined, [
		{ desc: GitHubUnavailableSchema, value: create(GitHubUnavailableSchema) },
	]);
	const required = new ConnectError("install it", Code.FailedPrecondition, undefined, [
		{ desc: InstallationRequiredSchema, value: create(InstallationRequiredSchema) },
	]);
	const moved = new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
	expect(isGitHubUnavailable(unavailable)).toBe(true);
	expect(isGitHubUnavailable(moved)).toBe(false);
	expect(isRevisionConflict(moved)).toBe(true);
	expect(isRevisionConflict(unavailable)).toBe(false);
	expect(isRevisionConflict(required)).toBe(false);
	expect(isRevisionConflict(new ConnectError("no", Code.NotFound))).toBe(false);
	expect(isRevisionConflict(new Error("plain"))).toBe(false);
});
