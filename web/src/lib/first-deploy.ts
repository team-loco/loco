import { serverAnswered } from "@/lib/error-handler";

/** What became of a new resource whose first deploy request failed. */
export type FailedDeploy = "removed" | "unconfirmed" | "left";

/**
 * The API creates a deployment in one transaction, so an error it sent back means nothing was deployed and
 * the empty resource is removed. When no answer arrived the request may have run, and the resource stays.
 */
export async function settleFailedDeploy(error: unknown, remove: () => Promise<unknown>): Promise<FailedDeploy> {
	if (!serverAnswered(error)) return "unconfirmed";
	try {
		await remove();
		return "removed";
	} catch {
		return "left";
	}
}

export function unconfirmedDeployText(noun: "service" | "job"): string {
	return `The ${noun} was created and may have been deployed. Check it before deploying again.`;
}
