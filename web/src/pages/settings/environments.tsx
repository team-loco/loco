import type { ReactNode } from "react";

import { InlineCodeList, withCode } from "@/components/design/InlineCode";

const SHOWN_SECRETS = 5;

/** Names the secrets that deleting an environment also deletes; null while they are unknown. */
export function deleteDescription(workspaceName: string, secretNames: string[] | null): ReactNode {
	const base = withCode`This removes the environment from ${workspaceName}. Loco refuses while it still has deployments or volumes, including deleted volumes that can be restored.`;
	if (secretNames === null) return <>{base} It also permanently deletes its secrets.</>;
	if (secretNames.length === 0) return base;
	const more = secretNames.length - SHOWN_SECRETS;
	const noun = secretNames.length === 1 ? "secret" : "secrets";
	return (
		<>
			{base} It also permanently deletes its {secretNames.length.toString()} {noun}:{" "}
			<InlineCodeList names={secretNames.slice(0, SHOWN_SECRETS)}>
				{more > 0 ? `${more.toString()} more` : undefined}
			</InlineCodeList>
			.
		</>
	);
}
