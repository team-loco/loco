import { useQuery } from "@connectrpc/connect-query";
import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { CopyButton } from "@/components/design/CopyButton";
import { PartialError } from "@/components/design/ErrorState";
import { FactsStrip } from "@/components/design/FactsStrip";
import { Section } from "@/components/design/Page";
import { useHeldRead } from "@/hooks/useHeldError";

import { referenceOf } from "./variables";

/** How others connect to a service that has a connection variable; nothing for a service without one. */
export function ConnectSection({ resourceId, environmentId }: { resourceId: string; environmentId: string }) {
	// The listing of one resource leaves out variables that read secrets, so this reads the whole environment's.
	const query = useQuery(listResourceOutputs, { environmentId });
	const error = useHeldRead(query);
	const mine = query.data?.resources.find((resource) => resource.resourceId === resourceId);
	const connections = mine?.outputs.filter((output) => output.connection) ?? [];
	if (error === null && (mine === undefined || connections.length === 0)) return null;
	const builtIn = (key: string) => mine?.outputs.find((output) => output.builtIn && output.key === key)?.value;
	const host = builtIn("PRIVATE_HOST");
	const port = builtIn("PORT");
	const facts = [
		...(host === undefined ? [] : [{ label: "Private host", value: <span className="font-mono">{host}</span> }]),
		...(port === undefined ? [] : [{ label: "Port", value: <span className="font-mono">{port}</span> }]),
	];

	return (
		<Section title="Connect">
			{error !== null && (
				<div className="px-5 py-4">
					<PartialError title="Couldn’t load how to connect" error={error} onRetry={query.refetch} />
				</div>
			)}
			{mine !== undefined && connections.length > 0 && (
				<div className="flex flex-col gap-3 px-5 py-4">
					<p className="m-0 text-[13px] text-fg3">
						To connect another service or job, set one of its variables to this reference.
					</p>
					{connections.map((output) => {
						const ref = referenceOf(mine.resourceSlug, output.key);
						return (
							<div key={output.key} className="flex items-center gap-2">
								<code className="min-w-0 font-mono text-[12.5px] [overflow-wrap:anywhere]">{ref}</code>
								<CopyButton text={ref} name={`Copy ${ref}`} />
							</div>
						);
					})}
					<FactsStrip facts={facts} />
				</div>
			)}
		</Section>
	);
}
