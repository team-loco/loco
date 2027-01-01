import { useMutation, useTransport } from "@connectrpc/connect-query";
import { addResource } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { EnvironmentKind } from "@gen/loco/environment/v1/environment_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { SearchSelect } from "@/components/design/SearchSelect";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { invalidateResourceSettings } from "@/hooks/workspace-resources";
import { standardEnvironments } from "@/lib/previews";
import { toastConnectError } from "@/lib/error-handler";
import { mountedVolume } from "@/lib/volume";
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
	const { environments, isLoading } = useEnvironments();
	const add = useMutation(addResource);
	const queryClient = useQueryClient();
	const transport = useTransport();
	const [picked, setPicked] = useState<string | undefined>(undefined);

	if (isLoading)
		return (
			<Section>
				<Skeleton aria-label="Loading environments" className="h-36 w-full" />
			</Section>
		);

	const target = environments.find((env) => env.id === environmentId);
	// Previews take their settings from their base environment; they are never copied from or into.
	const targetIsPreview = target?.kind === EnvironmentKind.PREVIEW;
	const sources = targetIsPreview
		? []
		: standardEnvironments(environments).filter((env) => resource.environments.some((c) => c.environmentId === env.id));
	const sourceId = picked ?? sources[0]?.id;
	const targetName = target?.name ?? "this environment";
	const sourceHasVolume = sourceId !== undefined && mountedVolume(resource, sourceId) !== undefined;
	const inWorkspace = activeOrgId !== null && activeWorkspaceId !== null;
	// The copy also writes the environment's secrets, which needs write on the workspace.
	const canAdd = inWorkspace && holds(activeOrgId, activeWorkspaceId, Scope.WRITE);

	const submit = async () => {
		if (sourceId === undefined) return;
		try {
			await add.mutateAsync({ resourceId: resource.id, environmentId, sourceEnvironmentId: sourceId });
		} catch (err) {
			toastConnectError(err, "Failed to add the resource");
			return;
		}
		toast.success(withCode`Added ${resource.name} to ${targetName}`);
		await invalidateResourceSettings(queryClient, transport, resource.workspaceId);
		await onAdded();
	};

	const action =
		sources.length === 0 ? undefined : (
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
		);
	return (
		<Section>
			<EmptyState title={withCode`Not in ${targetName} yet`} action={action}>
				{targetIsPreview ? (
					<>
						A preview takes its settings from its base environment. Deploy <InlineCode>{resource.name}</InlineCode>{" "}
						there to run it in this preview.
					</>
				) : sources.length === 0 ? (
					<>
						<InlineCode>{resource.name}</InlineCode> has settings in no environment. Deploy it with{" "}
						<InlineCode>loco deploy</InlineCode>.
					</>
				) : (
					<>
						Add <InlineCode>{resource.name}</InlineCode> with its image, variables, command, regions, sizing, health
						check, GitHub source and the secrets it reads, copied from{" "}
						{sources.length === 1 ? <InlineCode>{sources[0]?.name ?? ""}</InlineCode> : "the environment you choose"}.{" "}
						{sourceHasVolume && (
							<>
								<InlineCode>{targetName}</InlineCode> gets its own empty volume of the same size, or the one it still
								has, with its files.{" "}
							</>
						)}
						Nothing deploys and no domain is copied.
					</>
				)}
			</EmptyState>
		</Section>
	);
}
