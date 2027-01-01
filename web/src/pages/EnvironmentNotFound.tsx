import type { Environment } from "@gen/loco/environment/v1/environment_pb";

import { PageTitle } from "@/components/PageTitle";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { withCode } from "@/components/design/InlineCode";
import { Page } from "@/components/design/Page";

/** What a workspace page shows when its address names an environment the workspace does not have. */
export function EnvironmentNotFound({
	name,
	environments,
	onOpen,
}: {
	name: string;
	environments: Environment[];
	onOpen: (environment: Environment) => void;
}) {
	return (
		<Page>
			<PageTitle title="Environment not found" />
			<EmptyHero title="Environment not found" subtitle={withCode`This workspace has no environment named ${name}.`}>
				<div className="mt-1.5 flex flex-wrap justify-center gap-2">
					{environments.map((environment) => (
						<Button
							key={environment.id}
							variant="outline"
							onClick={() => {
								onOpen(environment);
							}}
						>
							{environment.name}
						</Button>
					))}
				</div>
			</EmptyHero>
		</Page>
	);
}
