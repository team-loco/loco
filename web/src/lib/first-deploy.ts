import { serverAnswered } from "@/lib/error-handler";

/** What became of a new resource whose first deploy request failed. */
export type FailedDeploy = "removed" | "unconfirmed" | "left";

/** Removes the empty resource when the API answered with an error; keeps it when no answer arrived. */
export async function settleFailedDeploy(error: unknown, remove: () => Promise<unknown>): Promise<FailedDeploy> {
	if (!serverAnswered(error)) return "unconfirmed";
	try {
		await remove();
		return "removed";
	} catch {
		return "left";
	}
}

export type DeployNoun = "service" | "job";

export function unconfirmedDeployText(noun: DeployNoun): string {
	return `The ${noun} was created and may have been deployed. Check it before deploying again.`;
}

export function leftText(noun: DeployNoun): string {
	return `The ${noun} exists without a deployment.`;
}
