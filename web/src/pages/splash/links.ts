export const GITHUB_URL = "https://github.com/team-loco/loco";
const configuredDocs = window.locoConfig?.docsURL;
export const DOCS_URL = (
	configuredDocs === undefined || configuredDocs === "" ? "https://docs.loco.build" : configuredDocs
).replace(/\/+$/, "");
export const DOCS_GET_STARTED = `${DOCS_URL}/getting-started/install/`;
export const DOCS_LOGS = `${DOCS_URL}/reference/log-queries/`;
export const DOCS_TRACES = `${DOCS_URL}/operations/applications/#trace-sampling`;
export const DOCS_OPERATIONS = `${DOCS_URL}/operations/applications/`;
export const INSTALL_COMMAND = `curl -fsSL ${window.location.origin}/install.sh | sh`;
export const AGENT_PROMPT = `Deploy my app to Loco: ${window.location.origin}/skills.md`;
export const COPIED_MS = 1600;
export const SELF_HOST_URL = `${DOCS_URL}/operations/self-hosting/`;
export const STATUS_URL = "https://status.staging.loco.build";
