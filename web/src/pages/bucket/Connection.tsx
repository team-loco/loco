import type { ConnectError } from "@connectrpc/connect";
import type { UseQueryResult } from "@tanstack/react-query";
import { CheckIcon, EyeIcon, EyeOffIcon } from "lucide-react";
import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { ListResourceOutputsResponse, Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { InlineCode } from "@/components/design/InlineCode";
import { Skeleton } from "@/components/design/Skeleton";
import { maskSecret } from "@/components/design/SecretValue";
import { maybeTsMs } from "@/lib/time";
import { useCopy } from "@/hooks/useCopy";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useEnvironments } from "@/hooks/useEnvironment";
import { BUCKET_KEYS, bucketAddress, locoYamlSnippet } from "@/lib/bucket";
import { environmentDomain } from "@/lib/resource-status";
import { ConnectionVariables } from "@/pages/resource/VariablesSection";

import { SECRET_MASK } from "./bucket-page";
import { useSecretKey } from "./bucket-secret";

const COPIED_MS = 1600;
const YAML_KEY = "yaml";

function SecretKey({
	resourceId,
	environmentId,
	canWrite,
}: {
	resourceId: string;
	environmentId: string;
	canWrite: boolean;
}) {
	const { value, pending, toggle } = useSecretKey(resourceId, environmentId);
	const label = value === undefined ? "Show value" : "Hide value";
	return (
		<span className="inline-flex items-center gap-1.5">
			<span data-secret-value="">{maskSecret(value ?? SECRET_MASK, value !== undefined)}</span>
			<Button
				variant="ghost"
				size="icon-xs"
				aria-label={label}
				aria-pressed={value !== undefined}
				disabled={pending || !canWrite}
				title={canWrite ? undefined : NEEDS_WRITE}
				onClick={toggle}
			>
				{value === undefined ? <EyeIcon /> : <EyeOffIcon />}
			</Button>
		</span>
	);
}

/** The variables a bucket provides and the loco.yaml block that reads them. */
export function Connection({
	resource,
	environmentId,
	canWrite,
	query,
}: {
	resource: Resource;
	environmentId: string;
	canWrite: boolean;
	query: UseQueryResult<ListResourceOutputsResponse, ConnectError>;
}) {
	const [copied, copy] = useCopy(COPIED_MS);
	const { environments } = useEnvironments();
	const envName = environments.find((env) => env.id === environmentId)?.name ?? "this environment";
	const address = bucketAddress(environmentDomain(resource, environmentId));
	const mine = query.data?.resources.find((r) => r.resourceId === resource.id);
	const keysMadeAt = maybeTsMs(mine?.keysCreatedAt);
	const outputs = BUCKET_KEYS.flatMap((key) => mine?.outputs.find((o) => o.key === key) ?? []);
	return (
		<Section
			id="connection"
			title="Connection details"
			card={false}
			actions={
				<Button
					variant="ghost"
					size="sm"
					className="bg-panel2 text-foreground"
					title="The env block for a service, with every variable as a reference"
					onClick={() => {
						copy(YAML_KEY, locoYamlSnippet(resource.slug));
					}}
				>
					{copied === YAML_KEY && <CheckIcon />}
					{copied === YAML_KEY ? "Copied" : "Copy as loco.yaml"}
				</Button>
			}
		>
			<p className="m-0 -mt-1.5 text-[12.5px] text-fg3">
				Other resources in {envName} can use these to reach this bucket. An S3 client connects to{" "}
				<InlineCode>S3_ENDPOINT</InlineCode> with <InlineCode>S3_REGION</InlineCode> and names{" "}
				<InlineCode>S3_BUCKET</InlineCode> in each request; it reaches the bucket at its address
				{address === null ? (
					""
				) : (
					<>
						, <InlineCode>{address}</InlineCode>
					</>
				)}
				.
			</p>
			{query.error !== null && (
				<ErrorState
					error={query.error}
					what="the connection variables"
					rpc={listResourceOutputs}
					onRetry={query.refetch}
				/>
			)}
			{query.isPending && <Skeleton className="h-40 w-full rounded-card" />}
			{query.isSuccess && outputs.length === 0 && (
				<p className="m-0 text-[13px] text-fg3">The keys appear once the bucket is ready.</p>
			)}
			{outputs.length > 0 && (
				<ConnectionVariables
					resourceSlug={resource.slug}
					outputs={outputs}
					showHeading={false}
					secretValue={
						<SecretKey
							key={`${environmentId}:${keysMadeAt ?? ""}`}
							resourceId={resource.id}
							environmentId={environmentId}
							canWrite={canWrite}
						/>
					}
				/>
			)}
		</Section>
	);
}
