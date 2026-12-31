/** The command that signs the CLI in to the installation serving the dashboard at webURL; the CLI's own defaults name loco.build. */
export function signInCommand(apiURL: string, webURL: string): string {
	return webURL === "https://loco.build" ? "loco login" : `loco login --host ${apiURL} --web-host ${webURL}`;
}
