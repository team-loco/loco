import type { ConnectError } from "@connectrpc/connect";
import type { UseQueryResult } from "@tanstack/react-query";
import { CheckIcon, CopyIcon, EyeIcon, EyeOffIcon } from "lucide-react";
import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { ListResourceOutputsResponse, Resource } from "@gen/loco/resource/v1/resource_pb";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { Button } from "@/components/design/Button";
import { CopyButton } from "@/components/design/CopyButton";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { maskSecret } from "@/components/design/SecretValue";
import { cn } from "@/lib/utils";
import { maybeTsMs } from "@/lib/time";
import { useCopy } from "@/hooks/useCopy";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useEnvironments } from "@/hooks/useEnvironment";
import { BUCKET_KEYS, locoYamlSnippet } from "@/lib/bucket";
import { referenceOf } from "@/pages/resource/variables";

import { SECRET_MASK } from "./bucket-page";
import { useSecretKey } from "./bucket-secret";

const COPIED_MS = 1600;
const YAML_KEY = "yaml";
const SECRET_KEY = "secret";
const ROW =
	"grid items-center gap-x-4 grid-cols-[minmax(0,1fr)] gap-y-1.5 px-3.5 min-[1200px]:grid-cols-[minmax(0,1fr)_minmax(0,1.75fr)_minmax(0,1.6fr)]";

function SecretKey({
	resourceId,
	environmentId,
	canWrite,
}: {
	resourceId: string;
	environmentId: string;
	canWrite: boolean;
}) {
	const [copied, copyText] = useCopy();
	const { value, pending, toggle, copy } = useSecretKey(resourceId, environmentId, (key) => {
		copyText(SECRET_KEY, key);
	});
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
			<Button
				variant="ghost"
				size="icon-xs"
				aria-label={copied === null ? "Copy S3_SECRET_ACCESS_KEY" : "Copied"}
				disabled={pending || !canWrite}
				title={canWrite ? undefined : NEEDS_WRITE}
				onClick={copy}
			>
				{copied === null ? <CopyIcon /> : <CheckIcon className="text-ok-fg" />}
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
	const error = useHeldError(query.error, retrying(query));
	const mine = query.data?.resources.find((r) => r.resourceId === resource.id);
	const keysMadeAt = maybeTsMs(mine?.keysCreatedAt);
	const outputs = BUCKET_KEYS.flatMap((key) => mine?.outputs.find((o) => o.key === key) ?? []);
	return (
		<Section
			id="connection"
			title="Connection"
			card={false}
			actions={
				<Button
					variant="outline"
					size="sm"
					title="The env block for a service, with every variable as a reference"
					onClick={() => {
						copy(YAML_KEY, locoYamlSnippet(resource.slug));
					}}
				>
					{copied === YAML_KEY ? "Copied" : "Copy as loco.yaml"}
					{copied === YAML_KEY ? <CheckIcon /> : <CopyIcon />}
				</Button>
			}
		>
			<p className="m-0 -mt-1.5 text-[12.5px] text-fg3">
				Other resources in {envName} can use these to reach this bucket.
			</p>
			{error !== null && (
				<ErrorState error={error} what="the connection variables" rpc={listResourceOutputs} onRetry={query.refetch} />
			)}
			{query.isPending && error === null && <Skeleton className="h-40 w-full rounded-card" />}
			{query.isSuccess && outputs.length === 0 && (
				<p className="m-0 text-[13px] text-fg3">The keys appear once the bucket is ready.</p>
			)}
			{outputs.length > 0 && (
				<div className="overflow-hidden rounded-card border border-line text-[12.5px]">
					<div className={cn(ROW, "border-b border-line bg-panel py-2 text-fg3 max-[1199px]:hidden")}>
						<span>Variable</span>
						<span>Value</span>
						<span>Reference</span>
					</div>
					{outputs.map((output) => {
						const ref = referenceOf(resource.slug, output.key);
						return (
							<div key={output.key} className={cn(ROW, "border-b border-line py-2 font-mono last:border-b-0")}>
								<span className="font-medium">{output.key}</span>
								<span className="flex min-w-0 items-center gap-1.5 text-fg2">
									{output.secret ? (
										<SecretKey
											key={`${environmentId}:${keysMadeAt ?? ""}`}
											resourceId={resource.id}
											environmentId={environmentId}
											canWrite={canWrite}
										/>
									) : (
										<>
											<span className="break-all">{output.value}</span>
											<CopyButton text={output.value} name={`Copy ${output.key}`} />
										</>
									)}
								</span>
								<Button
									variant="outline"
									size="sm"
									className="max-w-full justify-self-start text-[11.5px] text-fg3"
									aria-label={`Copy ${ref}`}
									onClick={() => {
										copy(ref, ref);
									}}
								>
									<span className="truncate">{copied === ref ? "Copied" : ref}</span>
									{copied === ref ? <CheckIcon /> : <CopyIcon />}
								</Button>
							</div>
						);
					})}
				</div>
			)}
		</Section>
	);
}
