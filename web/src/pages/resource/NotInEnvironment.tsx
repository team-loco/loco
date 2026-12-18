import { useMutation } from "@connectrpc/connect-query";
import { addResource } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { SearchSelect } from "@/components/design/SearchSelect";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { toastConnectError } from "@/lib/error-handler";
import { toast } from "@/lib/toast";

/**
 * A service or job with no settings in the environment: it adds them, copied from an environment
 * that has them, and deploys nothing.
 */
export function NotInEnvironment({
	resource,
	environmentId,
	onAdded,
}: {
	resource: Resource;
	environmentId: string;
	onAdded: () => Promise<void>;
}) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const { environments } = useEnvironments();
	const add = useMutation(addResource);
	const target = environments.find((env) => env.id === environmentId);
	const sources = environments.filter((env) => resource.environments.some((c) => c.environmentId === env.id));
	const [picked, setPicked] = useState<string | undefined>(undefined);
	const sourceId = picked ?? sources[0]?.id;
	const targetName = target?.name ?? "this environment";
	// The copy also writes the environment's secrets, which needs write on the workspace.
	const canAdd =
		activeOrgId !== null && activeWorkspaceId !== null && holds(activeOrgId, activeWorkspaceId, Scope.WRITE);

	const submit = async () => {
		if (sourceId === undefined) return;
		try {
			await add.mutateAsync({ resourceId: resource.id, environmentId, sourceEnvironmentId: sourceId });
		} catch (err) {
			toastConnectError(err, "Failed to add the resource");
			return;
		}
		toast.success(withCode`Added ${resource.name} to ${targetName}`);
		await onAdded();
	};

	if (sources.length === 0)
		return (
			<Section>
				<EmptyState title={withCode`Not in ${targetName} yet`}>
					<InlineCode>{resource.name}</InlineCode> has settings in no environment. Deploy it with{" "}
					<InlineCode>loco deploy</InlineCode>.
				</EmptyState>
			</Section>
		);
	return (
		<Section>
			<EmptyState
				title={withCode`Not in ${targetName} yet`}
				action={
					<div className="flex w-[320px] max-w-full flex-col items-stretch gap-3 text-left">
						{sources.length > 1 && (
							<Field label="Copy settings from">
								<SearchSelect
									options={sources.map((env) => ({ value: env.id, label: env.name }))}
									value={sourceId ?? ""}
									placeholder="Choose an environment"
									searchPlaceholder="Search environments"
									onChange={setPicked}
								/>
							</Field>
						)}
						<Button
							disabled={!canAdd || add.isPending}
							title={canAdd ? undefined : "Requires Write on the workspace"}
							onClick={() => void submit()}
						>
							{add.isPending ? "Adding…" : `Add to ${targetName}`}
						</Button>
					</div>
				}
			>
				Add <InlineCode>{resource.name}</InlineCode> with its regions, sizing, health check, GitHub source and the
				secrets it reads, copied from{" "}
				{sources.length === 1 ? <InlineCode>{sources[0]?.name ?? ""}</InlineCode> : "the environment you choose"}.
				Nothing deploys and no domain is copied.
			</EmptyState>
		</Section>
	);
}
