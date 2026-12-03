import { ArrowUpRightIcon, PlusIcon } from "lucide-react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { CopyButton } from "@/components/design/CopyButton";
import { EmptyHero } from "@/components/design/EmptyHero";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { newResourcePath } from "@/lib/routes";
import { DOCS_GET_STARTED } from "@/pages/splash/links";

import { InlineCode } from "@/components/design/InlineCode";

const COMMANDS = ["loco login", "loco deploy"];
/** Shown wherever a page has nothing to list because no resource is deployed; `wholeWorkspace` for pages that read every environment. */
export function EmptyWorkspace({
	wholeWorkspace = false,
	title = "No resources",
	subtitle,
}: {
	wholeWorkspace?: boolean;
	title?: string;
	subtitle?: string;
}) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { environments, active, setActive } = useEnvironments();
	const otherEnv = wholeWorkspace ? undefined : environments.find((e) => e.id !== active?.id);
	const scope = wholeWorkspace || active === undefined ? subtitle : <InlineCode>{active.name}</InlineCode>;
	const newHref = newResourcePath(
		activeOrgId ?? "",
		activeWorkspaceId ?? "",
		active === undefined ? {} : { env: active.slug },
	);
	return (
		<EmptyHero title={title} subtitle={scope}>
			<div className="my-2 flex w-[min(380px,100%)] items-center justify-between gap-6 rounded-lg bg-background py-3.5 pr-3.5 pl-4 text-left ring-1 ring-line">
				<div className="flex flex-col gap-1.5 font-mono text-[13px]">
					{COMMANDS.map((cmd) => (
						<span key={cmd}>
							<span className="text-fg4">$ </span>
							{cmd}
						</span>
					))}
				</div>
				<CopyButton text={COMMANDS.join("\n")} name="Copy commands" />
			</div>
			<div className="flex flex-wrap justify-center gap-2">
				<Button size="lg" nativeButton={false} render={<Link to={newHref} />}>
					<PlusIcon />
					New resource
				</Button>
				<Button
					variant="outline"
					size="lg"
					nativeButton={false}
					render={<a href={DOCS_GET_STARTED} target="_blank" rel="noopener noreferrer" />}
				>
					Read the docs
					<ArrowUpRightIcon />
				</Button>
			</div>
			{otherEnv !== undefined && (
				<Button
					variant="link"
					className="mt-1"
					onClick={() => {
						setActive(otherEnv);
					}}
				>
					View {otherEnv.name} instead
				</Button>
			)}
		</EmptyHero>
	);
}
