import { Code, ConnectError } from "@connectrpc/connect";
import type { CreateDeploymentRequestJson } from "@gen/loco/deployment/v1/deployment_pb";
import {
	GitHubUnavailableSchema,
	InstallationRequiredSchema,
	type Installation,
	type Source,
} from "@gen/loco/github/v1/github_pb";

/** The repository settings of a service in one environment, as the form edits them. */
export interface SourceForm {
	/** The installation (account) the repository is read through; a decimal string so drafts store as JSON. */
	installationId: string;
	repository: string;
	branch: string;
	folder: string;
	dockerfilePath: string;
}

/** What a deploy from a repository has finished; a retry continues after these steps and never repeats them. */
export interface SourceProgress {
	resourceId: string | undefined;
	sourceSaved: boolean;
	buildId: string | undefined;
	/** The regions the service was created with; a retry keeps them whatever availability becomes. */
	regions?: string[] | undefined;
	/** The port the service was created with, empty for a worker; a retry keeps it whatever the Dockerfile now exposes. */
	port?: string | undefined;
	/** The deployment request being sent, idempotency key included; the next attempt resends it as it is before anything else. */
	pending?: CreateDeploymentRequestJson | undefined;
	/** The pending request reached the server, so the deployment exists and nothing creates another. */
	deployed?: boolean | undefined;
}

export const EMPTY_PROGRESS: SourceProgress = {
	resourceId: undefined,
	sourceSaved: false,
	buildId: undefined,
	regions: undefined,
	port: undefined,
	pending: undefined,
	deployed: undefined,
};

export const EMPTY_SOURCE: SourceForm = {
	installationId: "",
	repository: "",
	branch: "",
	folder: ".",
	dockerfilePath: "",
};

/** A stored source form, or null when the value is not one. */
export function parseSourceForm(value: unknown): SourceForm | null {
	if (typeof value !== "object" || value === null) return null;
	const stored = value as Record<string, unknown>;
	const text = (field: keyof SourceForm) => (typeof stored[field] === "string" ? stored[field] : EMPTY_SOURCE[field]);
	return {
		installationId: text("installationId"),
		repository: text("repository"),
		branch: text("branch"),
		folder: text("folder"),
		dockerfilePath: text("dockerfilePath"),
	};
}

export interface SourceErrors {
	repository: string | null;
	branch: string | null;
	folder: string | null;
	dockerfilePath: string | null;
}

const SHORT_SHA_LENGTH = 7;

/** A path inside the repository: relative, no trailing slash and no `.`, `..` or empty parts. */
function relativePathError(path: string, what: string): string | null {
	if (path.startsWith("/")) return `${what} must be relative to the repository`;
	if (path.endsWith("/")) return `${what} can't end with a slash`;
	if (path.split("/").some((part) => part === "" || part === "." || part === "..")) {
		return `${what} can't contain empty, . or .. parts`;
	}
	return null;
}

export function folderError(folder: string): string | null {
	const trimmed = folder.trim();
	return trimmed === "" || trimmed === "." ? null : relativePathError(trimmed, "The folder");
}

export function dockerfileError(path: string): string | null {
	const trimmed = path.trim();
	return trimmed === "" ? null : relativePathError(trimmed, "The Dockerfile path");
}

export function sourceErrors(form: SourceForm): SourceErrors {
	return {
		repository: form.repository.trim() === "" ? "Choose a repository" : null,
		branch: form.branch.trim() === "" ? "Choose a branch" : null,
		folder: folderError(form.folder),
		dockerfilePath: dockerfileError(form.dockerfilePath),
	};
}

export function firstSourceError(errors: SourceErrors): string | null {
	return errors.repository ?? errors.branch ?? errors.folder ?? errors.dockerfilePath;
}

export function sourceFolder(form: Pick<SourceForm, "folder">): string {
	const trimmed = form.folder.trim();
	return trimmed === "" ? "." : trimmed;
}

export function sourceDockerfile(form: Pick<SourceForm, "dockerfilePath">): string | undefined {
	const trimmed = form.dockerfilePath.trim();
	return trimmed === "" ? undefined : trimmed;
}

/** The fields of a source as the API saves them. */
export function sourceFields(form: SourceForm) {
	const dockerfilePath = sourceDockerfile(form);
	return {
		repository: form.repository.trim(),
		branch: form.branch.trim(),
		folder: sourceFolder(form),
		...(dockerfilePath === undefined ? {} : { dockerfilePath }),
	};
}

/** The form for a saved source: its account is the installation whose account owns the repository. */
export function sourceToForm(source: Source, installations: readonly Installation[]): SourceForm {
	const owner = (source.repository.split("/")[0] ?? "").toLowerCase();
	const installation = installations.find((i) => i.accountLogin.toLowerCase() === owner);
	return {
		installationId: installation === undefined ? "" : installation.id.toString(),
		repository: source.repository,
		branch: source.branch,
		folder: source.folder,
		dockerfilePath: source.dockerfilePath ?? "",
	};
}

export function shortSha(commit: string): string {
	return commit.slice(0, SHORT_SHA_LENGTH);
}

/** What builds the saved source: its Dockerfile path, else a Dockerfile in the folder, else Railpack. */
export function builderLabel(dockerfilePath: string | undefined): string {
	return dockerfilePath === undefined ? "Dockerfile in the folder, else Railpack" : `Dockerfile ${dockerfilePath}`;
}

function hasDetail(
	error: unknown,
	schema: typeof GitHubUnavailableSchema | typeof InstallationRequiredSchema,
): boolean {
	return error instanceof ConnectError && error.findDetails(schema).length > 0;
}

/** The server has no GitHub App configured. */
export function isGitHubUnavailable(error: unknown): boolean {
	return hasDetail(error, GitHubUnavailableSchema);
}

/** No connected account can read the repository. */
export function isInstallationRequired(error: unknown): boolean {
	return hasDetail(error, InstallationRequiredSchema);
}

/** The server refused the save because the resource changed after the form loaded it. */
export function isRevisionConflict(error: unknown): boolean {
	return (
		error instanceof ConnectError &&
		error.code === Code.FailedPrecondition &&
		!hasDetail(error, GitHubUnavailableSchema) &&
		!hasDetail(error, InstallationRequiredSchema)
	);
}

/** The build output type of a deployment that runs a build. */
export const BUILD_OUTPUT_TYPE = "dockerfile";

export const UNAVAILABLE_TEXT = "Deploying from a repository isn't set up on this Loco server.";
export const MEMBERS_ONLY_TEXT = "Only members of the organization can build from a repository.";
